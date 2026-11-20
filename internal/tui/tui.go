// Package tui is the interactive dashboard: main's commit history with
// build status and staging/production markers, plus deploy actions.
package tui

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"scarlet/internal/config"
	"scarlet/internal/gh"
	"scarlet/internal/vps"
)

const commitLimit = 50

type mode int

const (
	modeList mode = iota
	modeConfirm
	modeChooseEnv
	modeRunning
	modeDone
	modeApps
)

type action struct {
	kind  string // deploy | rebuild
	env   string
	sha   string
	title string
}

type Model struct {
	app     *config.App
	commits []gh.Commit
	builds  map[string]gh.Build
	current map[string]vps.Container

	loading   bool
	err       error
	serverErr error
	flash     string

	cursor, offset int
	width, height  int

	mode    mode
	pending action
	lines   []string
	runErr  error
	ran     action
	spin    spinner.Model
	lineCh  <-chan string
	doneCh  <-chan error

	apps        []vps.Container
	others      []vps.Other
	appsLoading bool
	appsErr     error
}

func New(app *config.App) Model {
	sp := spinner.New()
	sp.Spinner = spinner.Dot
	sp.Style = lipgloss.NewStyle().Foreground(cAccent)
	return Model{app: app, loading: true, spin: sp, builds: map[string]gh.Build{}, current: map[string]vps.Container{}}
}

func Run(app *config.App) error {
	_, err := tea.NewProgram(New(app), tea.WithAltScreen()).Run()
	return err
}

// ---- messages ----

type dataMsg struct {
	commits   []gh.Commit
	builds    map[string]gh.Build
	current   map[string]vps.Container
	err       error
	serverErr error
	quiet     bool
}
type tickMsg struct{}
type lineMsg string
type doneMsg struct{ err error }
type appsMsg struct {
	cs     []vps.Container
	others []vps.Other
	err    error
}
type flashMsg string

func load(app *config.App, quiet bool) tea.Cmd {
	return func() tea.Msg {
		var wg sync.WaitGroup
		var m dataMsg
		var bErr error
		m.quiet = quiet
		wg.Add(3)
		go func() { defer wg.Done(); m.commits, m.err = gh.Commits(app.Repo, app.Branch, commitLimit) }()
		go func() { defer wg.Done(); m.builds, bErr = gh.Builds(app.Repo) }()
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			m.current, m.serverErr = vps.Current(ctx, app)
		}()
		wg.Wait()
		if m.err == nil && bErr != nil {
			m.err = bErr
		}
		return m
	}
}

func loadApps(s config.Server) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cs, others, err := vps.Status(ctx, s, vps.StatusOpts{Stats: true, All: true})
		return appsMsg{cs, others, err}
	}
}

func tick() tea.Cmd {
	return tea.Tick(10*time.Second, func(time.Time) tea.Msg { return tickMsg{} })
}

// lineWriter turns streamed output into lineMsgs.
type lineWriter struct {
	ch  chan<- string
	buf []byte
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}
		w.ch <- string(w.buf[:i])
		w.buf = w.buf[i+1:]
	}
	return len(p), nil
}

func waitLine(lc <-chan string, dc <-chan error) tea.Cmd {
	return func() tea.Msg {
		if l, ok := <-lc; ok {
			return lineMsg(l)
		}
		return doneMsg{<-dc}
	}
}

func (m *Model) start(a action) tea.Cmd {
	m.mode, m.ran, m.lines, m.runErr = modeRunning, a, nil, nil
	lc, dc := make(chan string, 64), make(chan error, 1)
	m.lineCh, m.doneCh = lc, dc
	app := m.app
	go func() {
		w := &lineWriter{ch: lc}
		var err error
		switch a.kind {
		case "deploy":
			err = vps.Deploy(context.Background(), app, a.env, a.sha, w)
		case "rebuild":
			fmt.Fprintf(w, "==> Triggering a build of %s on GitHub Actions\n", gh.Short(a.sha))
			if err = gh.Rebuild(app.Repo, app.Branch, a.sha); err == nil {
				fmt.Fprintln(w, "==> Build queued. It shows up in the list as ◐ building; deploy once it's ✓ built.")
			}
		}
		if len(w.buf) > 0 {
			lc <- string(w.buf)
		}
		close(lc)
		dc <- err
	}()
	return tea.Batch(m.spin.Tick, waitLine(lc, dc))
}

// ---- update ----

func (m Model) Init() tea.Cmd { return tea.Batch(load(m.app, false), m.spin.Tick, tick()) }

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.clampScroll()
		return m, nil

	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		return m, cmd

	case dataMsg:
		m.loading = false
		if msg.err != nil && !msg.quiet {
			m.err = msg.err
		}
		if msg.commits != nil {
			m.commits, m.err = msg.commits, nil
		}
		if msg.builds != nil {
			m.builds = msg.builds
		}
		m.serverErr = msg.serverErr
		if msg.current != nil {
			m.current = msg.current
		}
		m.clampScroll()
		return m, nil

	case tickMsg:
		cmds := []tea.Cmd{tick()}
		if m.mode == modeList && !m.loading && m.anyBuilding() {
			cmds = append(cmds, load(m.app, true))
		}
		return m, tea.Batch(cmds...)

	case lineMsg:
		m.lines = append(m.lines, string(msg))
		return m, waitLine(m.lineCh, m.doneCh)
	case doneMsg:
		m.mode, m.runErr = modeDone, msg.err
		return m, load(m.app, true)

	case appsMsg:
		m.appsLoading, m.apps, m.others, m.appsErr = false, msg.cs, msg.others, msg.err
		return m, nil

	case flashMsg:
		m.flash = string(msg)
		return m, nil

	case tea.KeyMsg:
		return m.key(msg)
	}
	return m, nil
}

func (m Model) key(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	s := k.String()
	if s == "ctrl+c" {
		return m, tea.Quit
	}
	switch m.mode {
	case modeRunning:
		return m, nil

	case modeDone:
		if s == "b" && errors.Is(m.runErr, vps.ErrImageMissing) {
			cmd := m.start(action{kind: "rebuild", sha: m.ran.sha})
			return m, cmd
		}
		m.mode = modeList
		return m, nil

	case modeConfirm:
		switch s {
		case "y", "Y", "enter":
			m.flash = ""
			cmd := m.start(m.pending)
			return m, cmd
		default:
			m.mode, m.flash = modeList, "Cancelled"
		}
		return m, nil

	case modeChooseEnv:
		m.mode = modeList
		env := map[string]string{"s": config.Staging, "p": config.Production}[s]
		if env == "" {
			return m, nil
		}
		return m.askRedeploy(env)

	case modeApps:
		switch s {
		case "esc", "a", "q":
			m.mode = modeList
		case "r":
			m.appsLoading = true
			return m, loadApps(m.app.Server)
		}
		return m, nil
	}

	// modeList
	m.flash = ""
	switch s {
	case "q", "esc":
		return m, tea.Quit
	case "up", "k":
		if m.cursor > 0 {
			m.cursor--
		}
	case "down", "j":
		if m.cursor < len(m.commits)-1 {
			m.cursor++
		}
	case "g", "home":
		m.cursor = 0
	case "G", "end":
		m.cursor = max(0, len(m.commits)-1)
	case "r":
		m.loading = true
		return m, load(m.app, false)
	case "a":
		m.mode, m.appsLoading = modeApps, true
		return m, loadApps(m.app.Server)
	case "s":
		return m.askDeploy(config.Staging)
	case "p":
		return m.askDeploy(config.Production)
	case "P":
		cur, ok := m.current[config.Staging]
		if !ok {
			m.flash = "Nothing on staging to promote"
			return m, nil
		}
		return m.confirm(action{kind: "deploy", env: config.Production, sha: cur.SHA,
			title: fmt.Sprintf("Promote staging (%s) to production?", gh.Short(cur.SHA))})
	case "R":
		m.mode = modeChooseEnv
	case "b":
		if c, ok := m.selected(); ok {
			return m.confirm(action{kind: "rebuild", sha: c.SHA, title: fmt.Sprintf("Rebuild image for %s?", c.Short())})
		}
	case "o":
		if c, ok := m.selected(); ok {
			openURL(c.URL)
		}
	case "O":
		if c, ok := m.selected(); ok {
			if b, ok := m.builds[c.SHA]; ok {
				openURL(b.URL)
			}
		}
	}
	m.clampScroll()
	return m, nil
}

func (m Model) askDeploy(env string) (tea.Model, tea.Cmd) {
	if _, ok := m.app.Environments[env]; !ok {
		m.flash = "No " + env + " environment in scarlet.yaml"
		return m, nil
	}
	c, ok := m.selected()
	if !ok {
		return m, nil
	}
	if cur, ok := m.current[env]; ok && cur.SHA == c.SHA && cur.State == "running" {
		m.flash = fmt.Sprintf("%s is already on %s. Use R to redeploy.", env, c.Short())
		return m, nil
	}
	b, hasBuild := m.builds[c.SHA]
	switch {
	case hasBuild && b.Running():
		m.flash = c.Short() + " is still building. Try again when it shows ✓"
		return m, nil
	case hasBuild && !b.Succeeded():
		m.flash = "Build of " + c.Short() + " " + b.Conclusion + ". Press b to rebuild, O to open the run."
		return m, nil
	}
	title := fmt.Sprintf("Deploy %s to %s?", c.Short(), env)
	if !hasBuild || m.expired(c.SHA) {
		title = fmt.Sprintf("No recent image for %s (it may have expired). Try deploying to %s anyway?", c.Short(), env)
	}
	return m.confirm(action{kind: "deploy", env: env, sha: c.SHA, title: title})
}

func (m Model) askRedeploy(env string) (tea.Model, tea.Cmd) {
	cur, ok := m.current[env]
	if !ok {
		m.flash = "Nothing deployed to " + env + " yet"
		return m, nil
	}
	return m.confirm(action{kind: "deploy", env: env, sha: cur.SHA,
		title: fmt.Sprintf("Redeploy %s on %s? (recreates the container, picks up env changes)", gh.Short(cur.SHA), env)})
}

func (m Model) confirm(a action) (tea.Model, tea.Cmd) {
	m.mode, m.pending = modeConfirm, a
	return m, nil
}

func (m Model) selected() (gh.Commit, bool) {
	if m.cursor < 0 || m.cursor >= len(m.commits) {
		return gh.Commit{}, false
	}
	return m.commits[m.cursor], true
}

func (m Model) anyBuilding() bool {
	for _, b := range m.builds {
		if b.Running() {
			return true
		}
	}
	return false
}

// expired approximates GHCR retention: only the newest N successful builds keep images.
func (m Model) expired(sha string) bool {
	n := 0
	for _, c := range m.commits {
		if b, ok := m.builds[c.SHA]; ok && b.Succeeded() {
			n++
		}
		if c.SHA == sha {
			return n > m.app.Retention
		}
	}
	return false
}

func (m *Model) listHeight() int {
	h := m.height - 8 - len(m.app.Environments)
	if h < 3 {
		h = 3
	}
	return h
}

func (m *Model) clampScroll() {
	h := m.listHeight()
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+h {
		m.offset = m.cursor - h + 1
	}
	if m.offset < 0 {
		m.offset = 0
	}
}

func openURL(u string) {
	if u == "" {
		return
	}
	cmd := "xdg-open"
	if runtime.GOOS == "darwin" {
		cmd = "open"
	}
	_ = exec.Command(cmd, u).Start()
}

// ---- view ----

var (
	cAccent  = lipgloss.Color("204")
	cDim     = lipgloss.Color("8")
	cGreen   = lipgloss.Color("10")
	cRed     = lipgloss.Color("9")
	cYellow  = lipgloss.Color("11")
	cBlue    = lipgloss.Color("12")
	cMagenta = lipgloss.Color("13")

	sTitle   = lipgloss.NewStyle().Bold(true).Foreground(cAccent)
	sDim     = lipgloss.NewStyle().Foreground(cDim)
	sSHA     = lipgloss.NewStyle().Foreground(cYellow)
	sSel     = lipgloss.NewStyle().Bold(true)
	sGreen   = lipgloss.NewStyle().Foreground(cGreen)
	sRed     = lipgloss.NewStyle().Foreground(cRed)
	sYellow  = lipgloss.NewStyle().Foreground(cYellow)
	sStaging = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(cBlue).Padding(0, 1)
	sProd    = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(cMagenta).Padding(0, 1)
	sOther   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(cDim).Padding(0, 1)
	sBox     = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(cDim).Padding(0, 1)
)

func envBadge(env string) string {
	switch env {
	case config.Staging:
		return sStaging.Render("STAGING")
	case config.Production:
		return sProd.Render("PROD")
	}
	return sOther.Render(strings.ToUpper(env))
}

func (m Model) View() string {
	if m.width == 0 {
		return ""
	}
	switch m.mode {
	case modeRunning, modeDone:
		return m.viewRun()
	case modeApps:
		return m.viewApps()
	}
	return m.viewList()
}

func (m Model) header() string {
	var b strings.Builder
	b.WriteString(sTitle.Render("scarlet") + "  " + sSel.Render(m.app.Name) + sDim.Render("  "+m.app.Repo+" · "+m.app.Server.String()))
	if m.loading {
		b.WriteString("  " + m.spin.View())
	}
	b.WriteString("\n\n")
	for _, env := range m.app.EnvNames() {
		e := m.app.Environments[env]
		where := e.Domain
		if where == "" {
			where = fmt.Sprintf("%s:%d", m.app.Server.Host, e.HostPort)
		}
		line := fmt.Sprintf("%-12s", env)
		if c, ok := m.current[env]; ok {
			state := sGreen.Render("●")
			if c.State != "running" {
				state = sRed.Render("●")
			}
			msg := ""
			for _, cm := range m.commits {
				if cm.SHA == c.SHA {
					msg = cm.Message
				}
			}
			line += state + " " + sSHA.Render(gh.Short(c.SHA)) + "  " + pad(truncate(msg, 40), 40) +
				sDim.Render("  "+ago(c.DeployedAt)+" · "+where)
		} else if m.serverErr != nil {
			line += sRed.Render("server unreachable")
		} else if !m.loading {
			line += sDim.Render("○ not deployed · " + where)
		}
		b.WriteString(" " + line + "\n")
	}
	return b.String()
}

func (m Model) viewList() string {
	var b strings.Builder
	b.WriteString(m.header())
	b.WriteString("\n")

	if m.err != nil {
		b.WriteString(sRed.Render(" "+m.err.Error()) + "\n")
	}

	deployed := map[string][]string{}
	for env, c := range m.current {
		deployed[c.SHA] = append(deployed[c.SHA], env)
	}

	h := m.listHeight()
	end := min(len(m.commits), m.offset+h)
	// fixed columns (cursor, sha, build, author, age) + room for env badges
	msgW := max(10, m.width-42-18)
	for i := m.offset; i < end; i++ {
		c := m.commits[i]
		cur := "  "
		msg := truncate(c.Message, msgW)
		if i == m.cursor {
			cur = sTitle.Render("› ")
			msg = sSel.Render(msg)
		}
		row := cur + sSHA.Render(c.Short()) + "  " + m.buildBadge(c.SHA) + "  " + pad(msg, msgW) +
			sDim.Render(fmt.Sprintf("  %-12s %4s", truncate(c.Author, 12), ago(c.Date)))
		for _, env := range []string{config.Staging, config.Production} {
			for _, e := range deployed[c.SHA] {
				if e == env {
					row += " " + envBadge(env)
				}
			}
		}
		b.WriteString(row + "\n")
	}
	for i := end - m.offset; i < h; i++ {
		b.WriteString("\n")
	}

	b.WriteString("\n")
	switch m.mode {
	case modeConfirm:
		b.WriteString(" " + sYellow.Render(m.pending.title) + sDim.Render("  [y/N]"))
	case modeChooseEnv:
		b.WriteString(" " + sYellow.Render("Redeploy which environment?") + sDim.Render("  [s]taging  [p]roduction  (esc to cancel)"))
	default:
		if m.flash != "" {
			b.WriteString(" " + sYellow.Render(m.flash))
		} else if m.serverErr != nil {
			b.WriteString(" " + sRed.Render("server: "+m.serverErr.Error()))
		}
	}
	b.WriteString("\n")
	b.WriteString(sDim.Render(truncate(" ↑↓ move · s staging · p prod · P promote · R redeploy · b rebuild · a apps · o/O open · r refresh · q quit", m.width)))
	return b.String()
}

func (m Model) buildBadge(sha string) string {
	b, ok := m.builds[sha]
	switch {
	case !ok:
		return sDim.Render(pad("· none", 10))
	case b.Running():
		return sYellow.Render(pad("◐ building", 10))
	case b.Succeeded() && m.expired(sha):
		return sDim.Render(pad("○ expired", 10))
	case b.Succeeded():
		return sGreen.Render(pad("✓ built", 10))
	case b.Conclusion == "cancelled":
		return sDim.Render(pad("⊘ cancelled", 10))
	default:
		return sRed.Render(pad("✗ failed", 10))
	}
}

func (m Model) viewRun() string {
	var b strings.Builder
	b.WriteString(m.header() + "\n")
	title := m.ran.title
	if m.ran.kind == "deploy" {
		title = fmt.Sprintf("Deploying %s → %s", gh.Short(m.ran.sha), m.ran.env)
	} else if m.ran.kind == "rebuild" {
		title = "Rebuilding " + gh.Short(m.ran.sha)
	}
	if m.mode == modeRunning {
		b.WriteString(" " + m.spin.View() + " " + sSel.Render(title) + "\n\n")
	} else if m.runErr != nil {
		b.WriteString(" " + sRed.Render("✗ "+title+" failed") + "\n\n")
	} else {
		b.WriteString(" " + sGreen.Render("✓ "+title+" done") + "\n\n")
	}

	n := max(3, m.height-12-len(m.app.Environments))
	lines := m.lines
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	var out []string
	for _, l := range lines {
		l = truncate(l, m.width-8)
		switch {
		case strings.HasPrefix(l, "!! "):
			l = sRed.Render(l)
		case strings.HasPrefix(l, "==> "):
			l = sDim.Render("==> ") + strings.TrimPrefix(l, "==> ")
		default:
			l = sDim.Render(l)
		}
		out = append(out, l)
	}
	if len(out) == 0 {
		out = []string{sDim.Render("connecting…")}
	}
	b.WriteString(sBox.Width(max(20, m.width-4)).Render(strings.Join(out, "\n")) + "\n\n")

	if m.mode == modeDone {
		if m.runErr != nil {
			b.WriteString(" " + sRed.Render(m.runErr.Error()) + "\n")
		}
		hint := " press any key to go back"
		if errors.Is(m.runErr, vps.ErrImageMissing) {
			hint = " b rebuild this commit · any other key to go back"
		}
		b.WriteString(sDim.Render(hint))
	}
	return b.String()
}

func (m Model) viewApps() string {
	var b strings.Builder
	b.WriteString(sTitle.Render("scarlet") + "  " + sSel.Render("apps on "+m.app.Server.String()))
	if m.appsLoading {
		b.WriteString("  " + m.spin.View())
	}
	b.WriteString("\n\n")
	if m.appsErr != nil {
		b.WriteString(sRed.Render(" "+m.appsErr.Error()) + "\n")
	}
	b.WriteString(AppsTable(m.apps, m.others, true))
	b.WriteString("\n" + sDim.Render(" r refresh · esc back"))
	return b.String()
}

// AppsTable renders containers for both the TUI and `scarlet apps`.
func AppsTable(cs []vps.Container, others []vps.Other, stats bool) string {
	var b strings.Builder
	head := fmt.Sprintf(" %-20s %-11s %-8s %-22s %-32s", "APP", "ENV", "COMMIT", "STATUS", "URL")
	if stats {
		head += fmt.Sprintf(" %-7s %s", "CPU", "MEM")
	}
	b.WriteString(sDim.Render(head) + "\n")
	if len(cs) == 0 {
		b.WriteString(sDim.Render(" no scarlet apps deployed yet") + "\n")
	}
	for _, c := range cs {
		url := c.Domain
		if url != "" {
			url = "https://" + url
		} else if c.HostPort != "" {
			url = ":" + c.HostPort
		}
		dot := sGreen.Render("●")
		if c.State != "running" {
			dot = sRed.Render("●")
		}
		line := fmt.Sprintf(" %-20s %-11s %s %s %-22s %-32s", truncate(c.App, 20), c.Env,
			sSHA.Render(pad(gh.Short(c.SHA), 7)), dot, truncate(c.Status, 20), truncate(url, 32))
		if stats {
			line += fmt.Sprintf(" %-7s %s", c.CPU, c.Mem)
		}
		b.WriteString(line + "\n")
	}
	if len(others) > 0 {
		b.WriteString("\n" + sDim.Render(" other containers") + "\n")
		for _, o := range others {
			dot := sGreen.Render("●")
			if o.State != "running" {
				dot = sRed.Render("●")
			}
			line := fmt.Sprintf(" %-20s %-28s %s %-22s", truncate(o.Name, 20), truncate(o.Image, 28), dot, truncate(o.Status, 20))
			if stats {
				line += fmt.Sprintf(" %-7s %s", o.CPU, o.Mem)
			}
			b.WriteString(line + "\n")
		}
	}
	return b.String()
}

// ---- helpers ----

func truncate(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if lipgloss.Width(s) <= n {
		return s
	}
	r := []rune(s)
	for len(r) > 0 && lipgloss.Width(string(r)) > n-1 {
		r = r[:len(r)-1]
	}
	return string(r) + "…"
}

func pad(s string, n int) string {
	if w := lipgloss.Width(s); w < n {
		return s + strings.Repeat(" ", n-w)
	}
	return s
}

func ago(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	d := time.Since(t)
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	case d < 30*24*time.Hour:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
	return t.Format("Jan 2")
}
