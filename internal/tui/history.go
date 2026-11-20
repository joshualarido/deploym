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

	tea "github.com/charmbracelet/bubbletea"

	"scarlet/internal/config"
	"scarlet/internal/editor"
	"scarlet/internal/gh"
	"scarlet/internal/vps"
)

const commitLimit = 50

type hmode int

const (
	hList hmode = iota
	hConfirm
	hChooseRedeploy
	hChooseLogs
	hChooseStop
	hChooseEdit
	hEdit
	hRunning
	hDone
)

type action struct {
	kind    string // deploy | rebuild | stop | start
	env     string
	sha     string
	message string
	title   string
}

// history is the per-app screen: main's commits, build status, env markers.
type history struct {
	id      int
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

	mode    hmode
	pending action
	ran     action
	lines   []string
	runErr  error
	lineCh  <-chan string
	doneCh  <-chan error
	changed bool // something was deployed; parent should refresh

	editor  *editor.Model
	editEnv string
}

// messages are tagged with the history id so a stale screen's replies are dropped.
type hDataMsg struct {
	id        int
	commits   []gh.Commit
	builds    map[string]gh.Build
	current   map[string]vps.Container
	err       error
	serverErr error
	quiet     bool
}
type hTickMsg struct{ id int }
type hLineMsg struct {
	id   int
	line string
}
type hDoneMsg struct {
	id  int
	err error
}
type backMsg struct{ changed bool }
type hEnvMsg struct {
	id      int
	env     string
	content string
	err     error
}

func newHistory(id int, app *config.App, current map[string]vps.Container, w, h int) *history {
	if current == nil {
		current = map[string]vps.Container{}
	}
	return &history{id: id, app: app, current: current, builds: map[string]gh.Build{}, loading: true, width: w, height: h}
}

func (m *history) init() tea.Cmd { return tea.Batch(m.load(false), m.tick()) }

func (m *history) load(quiet bool) tea.Cmd {
	app, id := m.app, m.id
	return func() tea.Msg {
		var wg sync.WaitGroup
		msg := hDataMsg{id: id, quiet: quiet}
		var bErr error
		wg.Add(3)
		go func() { defer wg.Done(); msg.commits, msg.err = gh.Commits(app.Repo, app.Branch, commitLimit) }()
		go func() { defer wg.Done(); msg.builds, bErr = gh.Builds(app.Repo) }()
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			msg.current, msg.serverErr = vps.Current(ctx, app)
		}()
		wg.Wait()
		if msg.err == nil && bErr != nil {
			msg.err = bErr
		}
		return msg
	}
}

func (m *history) tick() tea.Cmd {
	id := m.id
	return tea.Tick(10*time.Second, func(time.Time) tea.Msg { return hTickMsg{id} })
}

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

func (m *history) waitLine() tea.Cmd {
	lc, dc, id := m.lineCh, m.doneCh, m.id
	return func() tea.Msg {
		if l, ok := <-lc; ok {
			return hLineMsg{id, l}
		}
		return hDoneMsg{id, <-dc}
	}
}

func (m *history) start(a action) tea.Cmd {
	m.mode, m.ran, m.lines, m.runErr = hRunning, a, nil, nil
	lc, dc := make(chan string, 64), make(chan error, 1)
	m.lineCh, m.doneCh = lc, dc
	app := m.app
	go func() {
		w := &lineWriter{ch: lc}
		var err error
		switch a.kind {
		case "deploy":
			err = vps.Deploy(context.Background(), app, vps.DeployRequest{
				Env: a.env, SHA: a.sha, Message: a.message, Actor: gh.Actor()}, w)
		case "stop", "start":
			err = vps.SetRunning(context.Background(), app, a.env, a.kind == "start", w)
		case "rebuild":
			fmt.Fprintf(w, "==> Triggering a build of %s on GitHub Actions\n", gh.Short(a.sha))
			if err = gh.Rebuild(app.Repo, app.Branch, a.sha); err == nil {
				fmt.Fprintln(w, "==> Build queued. It shows up as ◐ building; deploy once it's ✓ built.")
			}
		}
		if len(w.buf) > 0 {
			lc <- string(w.buf)
		}
		close(lc)
		dc <- err
	}()
	return m.waitLine()
}

// update returns the command to run; busy reports a deploy in progress.
func (m *history) update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.clampScroll()
		if m.editor != nil {
			m.editor.SetSize(m.width, m.height)
		}
	case hEnvMsg:
		if msg.id != m.id {
			return nil
		}
		m.loading = false
		if msg.err != nil {
			m.flash = "Couldn't read the env file: " + msg.err.Error()
			return nil
		}
		return m.openEditor(msg.env, msg.content)
	case hDataMsg:
		if msg.id != m.id {
			return nil
		}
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
	case hTickMsg:
		if msg.id != m.id {
			return nil
		}
		cmds := []tea.Cmd{m.tick()}
		if m.mode == hList && !m.loading && m.anyBuilding() {
			cmds = append(cmds, m.load(true))
		}
		return tea.Batch(cmds...)
	case hLineMsg:
		if msg.id != m.id {
			return nil
		}
		m.lines = append(m.lines, msg.line)
		return m.waitLine()
	case hDoneMsg:
		if msg.id != m.id {
			return nil
		}
		m.mode, m.runErr = hDone, msg.err
		if msg.err == nil && m.ran.kind != "rebuild" {
			m.changed = true
		}
		return m.load(true)
	case tea.KeyMsg:
		return m.key(msg)
	}
	if m.mode == hEdit && m.editor != nil {
		return m.editorUpdate(msg)
	}
	return nil
}

func (m *history) loadEnv(env string) tea.Cmd {
	if _, ok := m.app.Environments[env]; !ok {
		m.flash = m.app.Name + " has no " + env + " environment"
		return nil
	}
	m.loading = true
	app, id := m.app, m.id
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		out, err := vps.PullEnv(ctx, app, env)
		return hEnvMsg{id, env, out, err}
	}
}

func (m *history) openEditor(env, content string) tea.Cmd {
	app := m.app
	title := app.Name + "/" + env + "  " + vps.EnvFilePath(app.Name, env)
	m.editor = editor.New(title, content, func(c string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		return vps.PushEnv(ctx, app, env, []byte(c))
	})
	m.editor.SetSize(m.width, m.height)
	m.mode, m.editEnv = hEdit, env
	return m.editor.Init()
}

// editorUpdate forwards msg to the editor and returns to the list once it closes.
func (m *history) editorUpdate(msg tea.Msg) tea.Cmd {
	cmd := m.editor.Update(msg)
	if !m.editor.Closed() {
		return cmd
	}
	saved, env := m.editor.Saved, m.editEnv
	m.editor, m.mode = nil, hList
	if !saved {
		m.flash = "No changes saved"
		return nil
	}
	cur, ok := m.current[env]
	if !ok {
		m.flash = "Saved. Nothing deployed on " + env + " yet; the next deploy picks it up."
		return nil
	}
	m.confirm(action{kind: "deploy", env: env, sha: cur.SHA, message: cur.Message,
		title: fmt.Sprintf("Env saved. Redeploy %s now to apply it?", env)})
	return nil
}

func (m *history) key(k tea.KeyMsg) tea.Cmd {
	s := k.String()
	switch m.mode {
	case hEdit:
		return m.editorUpdate(k)
	case hRunning:
		return nil
	case hDone:
		if s == "b" && errors.Is(m.runErr, vps.ErrImageMissing) {
			return m.start(action{kind: "rebuild", sha: m.ran.sha})
		}
		m.mode = hList
		return nil
	case hConfirm:
		if s == "y" || s == "Y" || s == "enter" {
			m.flash = ""
			return m.start(m.pending)
		}
		m.mode, m.flash = hList, "Cancelled"
		return nil
	case hChooseRedeploy, hChooseLogs, hChooseStop, hChooseEdit:
		mode := m.mode
		m.mode = hList
		env := map[string]string{"s": config.Staging, "p": config.Production}[s]
		if env == "" {
			return nil
		}
		switch mode {
		case hChooseLogs:
			return m.logs(env)
		case hChooseStop:
			m.askStopStart(env)
		case hChooseEdit:
			return m.loadEnv(env)
		default:
			m.askRedeploy(env)
		}
		return nil
	}

	m.flash = ""
	switch s {
	case "esc", "backspace":
		changed := m.changed
		return func() tea.Msg { return backMsg{changed} }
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
		return m.load(false)
	case "s":
		m.askDeploy(config.Staging)
	case "p":
		m.askDeploy(config.Production)
	case "P":
		cur, ok := m.current[config.Staging]
		if !ok {
			m.flash = "Nothing on staging to promote"
			return nil
		}
		m.confirm(action{kind: "deploy", env: config.Production, sha: cur.SHA, message: cur.Message,
			title: fmt.Sprintf("Promote staging (“%s”) to production?", truncate(deployTitle(cur), 50))})
	case "R":
		m.mode = hChooseRedeploy
	case "l":
		m.mode = hChooseLogs
	case "x":
		m.mode = hChooseStop
	case "e":
		m.mode = hChooseEdit
	case "b":
		if c, ok := m.selected(); ok {
			m.confirm(action{kind: "rebuild", sha: c.SHA, title: fmt.Sprintf("Rebuild the image for “%s”?", truncate(c.Message, 50))})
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
	return nil
}

func (m *history) logs(env string) tea.Cmd {
	if _, ok := m.current[env]; !ok {
		m.flash = "Nothing running on " + env
		return nil
	}
	return tea.ExecProcess(vps.LogsCommand(m.app, env, 200), func(error) tea.Msg { return nil })
}

func (m *history) askDeploy(env string) {
	if _, ok := m.app.Environments[env]; !ok {
		m.flash = m.app.Name + " has no " + env + " environment"
		return
	}
	c, ok := m.selected()
	if !ok {
		return
	}
	if cur, ok := m.current[env]; ok && cur.SHA == c.SHA && cur.Running() {
		m.flash = fmt.Sprintf("%s is already running this commit. Use R to redeploy.", env)
		return
	}
	b, hasBuild := m.builds[c.SHA]
	switch {
	case hasBuild && b.Running():
		m.flash = "Still building. Try again when it shows ✓ built"
		return
	case hasBuild && !b.Succeeded():
		m.flash = "That build " + b.Conclusion + ". Press b to rebuild, O to open the run."
		return
	}
	title := fmt.Sprintf("Deploy “%s” to %s?", truncate(c.Message, 50), env)
	if !hasBuild || m.expired(c.SHA) {
		title = fmt.Sprintf("No recent image for “%s” (may have expired). Try %s anyway?", truncate(c.Message, 40), env)
	}
	m.confirm(action{kind: "deploy", env: env, sha: c.SHA, message: c.Message, title: title})
}

func (m *history) askRedeploy(env string) {
	cur, ok := m.current[env]
	if !ok {
		m.flash = "Nothing deployed to " + env + " yet"
		return
	}
	m.confirm(action{kind: "deploy", env: env, sha: cur.SHA, message: cur.Message,
		title: fmt.Sprintf("Redeploy %s? Recreates the container with the same commit (picks up env changes).", env)})
}

// askStopStart stops env if it's running, or starts it again if it's stopped.
func (m *history) askStopStart(env string) {
	cur, ok := m.current[env]
	if !ok {
		m.flash = "Nothing deployed to " + env + " yet"
		return
	}
	if cur.Running() {
		m.confirm(action{kind: "stop", env: env, sha: cur.SHA, message: cur.Message,
			title: fmt.Sprintf("Stop %s? It goes offline until you start it again (x).", env)})
		return
	}
	m.confirm(action{kind: "start", env: env, sha: cur.SHA, message: cur.Message,
		title: fmt.Sprintf("Start %s again on “%s”?", env, truncate(deployTitle(cur), 40))})
}

func (m *history) confirm(a action) { m.mode, m.pending = hConfirm, a }

func (m *history) selected() (gh.Commit, bool) {
	if m.cursor < 0 || m.cursor >= len(m.commits) {
		return gh.Commit{}, false
	}
	return m.commits[m.cursor], true
}

func (m *history) anyBuilding() bool {
	for _, b := range m.builds {
		if b.Running() {
			return true
		}
	}
	return false
}

// expired approximates GHCR retention: only the newest N successful builds keep images.
func (m *history) expired(sha string) bool {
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

// behind is how many commits on main are newer than sha (-1 if unknown).
func (m *history) behind(sha string) int {
	for i, c := range m.commits {
		if c.SHA == sha {
			return i
		}
	}
	return -1
}

func (m *history) listHeight() int { return max(3, m.height-9-len(m.app.Environments)) }

func (m *history) clampScroll() {
	h := m.listHeight()
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+h {
		m.offset = m.cursor - h + 1
	}
	m.offset = max(0, m.offset)
}

func openURL(u string) {
	if u == "" {
		return
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", u)
	case "windows":
		// Not `cmd /c start`: cmd.exe treats & in the URL as a command separator.
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u)
	default:
		cmd = exec.Command("xdg-open", u)
	}
	_ = cmd.Start()
}

// ---- view ----

func (m *history) header(spin string) string {
	var b strings.Builder
	b.WriteString(sTitle.Render("scarlet") + sDim.Render(" › "+m.app.ServerName+" › ") + sSel.Render(m.app.Name) +
		sDim.Render("  "+m.app.Repo))
	if m.loading {
		b.WriteString("  " + spin)
	}
	b.WriteString("\n\n")
	staging, hasStaging := m.current[config.Staging]
	titleW := max(20, min(50, m.width-62))
	for _, env := range m.app.EnvNames() {
		line := " " + pad(envLabel(env), 12)
		c, ok := m.current[env]
		switch {
		case ok:
			title := deployTitle(c)
			if t := m.commitMessage(c.SHA); c.Message == "" && t != "" {
				title = t
			}
			same := env != config.Staging && hasStaging && staging.SHA == c.SHA
			line += dot(c.Running()) + " " + pad(truncate(title, titleW), titleW) + "  " +
				deployMeta(c, m.behind(c.SHA), same)
		case m.serverErr != nil:
			line += sRed.Render("server unreachable")
		case !m.loading:
			line += sDim.Render("○ not deployed yet")
		}
		b.WriteString(line + "\n")
	}
	return b.String()
}

func (m *history) commitMessage(sha string) string {
	for _, c := range m.commits {
		if c.SHA == sha {
			return c.Message
		}
	}
	return ""
}

func (m *history) view(spin string) string {
	if m.mode == hEdit && m.editor != nil {
		return m.editor.View()
	}
	if m.mode == hRunning || m.mode == hDone {
		return m.viewRun(spin)
	}
	var b strings.Builder
	b.WriteString(m.header(spin) + "\n")
	if m.err != nil {
		b.WriteString(sRed.Render(" "+m.err.Error()) + "\n")
	}

	deployed := map[string][]string{}
	for _, env := range m.app.EnvNames() {
		if c, ok := m.current[env]; ok {
			deployed[c.SHA] = append(deployed[c.SHA], env)
		}
	}

	h := m.listHeight()
	end := min(len(m.commits), m.offset+h)
	msgW := max(10, m.width-42-18) // fixed columns + room for env badges
	for i := m.offset; i < end; i++ {
		c := m.commits[i]
		cur := "  "
		msg := truncate(c.Message, msgW)
		if i == m.cursor {
			cur = sTitle.Render("› ")
			msg = sSel.Render(msg)
		}
		row := cur + m.buildBadge(c.SHA) + "  " + pad(msg, msgW) +
			sDim.Render(fmt.Sprintf("  %-12s %4s  ", truncate(c.Author, 12), ago(c.Date))) + sSHA.Render(c.Short())
		for _, env := range deployed[c.SHA] {
			row += " " + envBadge(env)
		}
		b.WriteString(row + "\n")
	}
	if !m.loading && len(m.commits) == 0 && m.err == nil {
		b.WriteString(sDim.Render(" No commits on "+m.app.Branch+" yet.") + "\n")
		end++
	}
	for i := end - m.offset; i < h; i++ {
		b.WriteString("\n")
	}

	b.WriteString("\n")
	switch m.mode {
	case hConfirm:
		b.WriteString(" " + sYellow.Render(m.pending.title) + sDim.Render("  [y/N]"))
	case hChooseRedeploy:
		b.WriteString(" " + sYellow.Render("Redeploy which environment?") + sDim.Render("  [s]taging  [p]roduction"))
	case hChooseStop:
		b.WriteString(" " + sYellow.Render("Stop/start which environment?") + sDim.Render("  [s]taging  [p]roduction"))
	case hChooseEdit:
		b.WriteString(" " + sYellow.Render("Edit env for which environment?") + sDim.Render("  [s]taging  [p]roduction"))
	case hChooseLogs:
		b.WriteString(" " + sYellow.Render("Logs for which environment?") + sDim.Render("  [s]taging  [p]roduction  (ctrl+c to leave logs)"))
	default:
		if m.flash != "" {
			b.WriteString(" " + sYellow.Render(m.flash))
		} else if m.serverErr != nil {
			b.WriteString(" " + sRed.Render("server: "+m.serverErr.Error()))
		}
	}
	b.WriteString("\n")
	b.WriteString(sDim.Render(truncate(" s staging · p prod · P promote · R redeploy · x stop/start · e env · l logs · b rebuild · o/O open · r refresh · esc back · q quit", m.width)))
	return b.String()
}

func (m *history) buildBadge(sha string) string {
	b, ok := m.builds[sha]
	switch {
	case !ok:
		return sDim.Render(pad("· no build", 11))
	case b.Running():
		return sYellow.Render(pad("◐ building", 11))
	case b.Succeeded() && m.expired(sha):
		return sDim.Render(pad("○ expired", 11))
	case b.Succeeded():
		return sGreen.Render(pad("✓ built", 11))
	case b.Conclusion == "cancelled":
		return sDim.Render(pad("⊘ cancelled", 11))
	default:
		return sRed.Render(pad("✗ failed", 11))
	}
}

func (m *history) viewRun(spin string) string {
	var b strings.Builder
	b.WriteString(m.header(spin) + "\n")
	title := m.ran.title
	switch m.ran.kind {
	case "deploy":
		title = fmt.Sprintf("Deploying “%s” → %s", truncate(m.ran.message, 50), m.ran.env)
	case "rebuild":
		title = "Rebuilding " + gh.Short(m.ran.sha)
	case "stop":
		title = "Stopping " + m.ran.env
	case "start":
		title = "Starting " + m.ran.env
	}
	switch {
	case m.mode == hRunning:
		b.WriteString(" " + spin + " " + sSel.Render(title) + "\n\n")
	case m.runErr != nil:
		b.WriteString(" " + sRed.Render("✗ "+title+" failed") + "\n\n")
	default:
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

	if m.mode == hDone {
		var busy *vps.BusyError
		switch {
		case errors.As(m.runErr, &busy):
			b.WriteString(" " + sYellow.Render(busy.Error()) + "\n")
		case m.runErr != nil:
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
