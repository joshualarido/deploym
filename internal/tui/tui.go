// Package tui is the interactive dashboard: servers → apps → commit history.
package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"scarlet/internal/config"
	"scarlet/internal/fleet"
	"scarlet/internal/gh"
	"scarlet/internal/vps"
)

type screen int

const (
	scrServers screen = iota
	scrApps
	scrHistory
	scrStats
)

type Model struct {
	servers []fleet.Server
	states  map[int]fleet.State
	loading map[int]bool
	behind  map[string]int

	screen         screen
	srv            int // selected server
	srvCur, appCur int
	showOthers     bool

	hist    *history
	histSeq int

	stats    *serverStats
	statsSeq int

	repo   string // repo of the cwd, used to jump straight to its app
	routed bool

	width, height int
	spin          spinner.Model
}

// New builds the dashboard model. repo (optional) is the cwd's GitHub repo.
func New(servers []fleet.Server, repo string) Model {
	sp := spinner.New()
	sp.Spinner = spinner.Dot
	sp.Style = lipgloss.NewStyle().Foreground(cAccent)
	m := Model{servers: servers, states: map[int]fleet.State{}, loading: map[int]bool{},
		behind: map[string]int{}, spin: sp, repo: repo}
	if len(servers) == 1 {
		m.screen = scrApps
	}
	for i := range servers {
		m.loading[i] = true
	}
	return m
}

func Run(servers []fleet.Server, repo string) error {
	_, err := tea.NewProgram(New(servers, repo), tea.WithAltScreen()).Run()
	return err
}

type stateMsg struct {
	idx   int
	st    fleet.State
	stats bool
}
type behindMsg struct {
	key string
	n   int
}

func (m Model) loadServer(i int, stats bool) tea.Cmd {
	s := m.servers[i]
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		ov, err := vps.LoadOverview(ctx, s.Name, s.Server, vps.OverviewOpts{Stats: stats, All: true})
		return stateMsg{idx: i, st: fleet.State{Server: s, Overview: ov, Err: err}, stats: stats}
	}
}

func behindKey(a *config.App, env, sha string) string {
	return a.ServerName + "|" + a.Name + "|" + env + "|" + sha
}

func (m Model) fetchBehind(ov *vps.Overview) tea.Cmd {
	var cmds []tea.Cmd
	for _, a := range ov.Apps {
		for env, c := range ov.Deployed(a.Name) {
			key := behindKey(a, env, c.SHA)
			if _, ok := m.behind[key]; ok {
				continue
			}
			repo, sha, branch := a.Repo, c.SHA, a.Branch
			cmds = append(cmds, func() tea.Msg {
				n, err := gh.Behind(repo, sha, branch)
				if err != nil {
					n = -1
				}
				return behindMsg{key, n}
			})
		}
	}
	return tea.Batch(cmds...)
}

func (m Model) Init() tea.Cmd {
	cmds := []tea.Cmd{m.spin.Tick}
	for i := range m.servers {
		cmds = append(cmds, m.loadServer(i, false))
	}
	return tea.Batch(cmds...)
}

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		if m.hist != nil {
			m.hist.update(msg)
		}
		return m, nil

	case spinner.TickMsg:
		var cmd tea.Cmd
		m.spin, cmd = m.spin.Update(msg)
		return m, cmd

	case stateMsg:
		// keep the previous overview if only the stats refresh failed
		if prev, ok := m.states[msg.idx]; !(ok && msg.st.Err != nil && msg.stats && prev.Overview != nil) {
			m.states[msg.idx] = msg.st
		}
		m.loading[msg.idx] = false
		var cmds []tea.Cmd
		if msg.st.Err == nil {
			cmds = append(cmds, m.fetchBehind(msg.st.Overview))
			if !msg.stats {
				cmds = append(cmds, m.loadServer(msg.idx, true)) // fill in memory usage
			}
		}
		if cmd := m.autoRoute(msg.idx); cmd != nil {
			cmds = append(cmds, cmd)
		}
		return m, tea.Batch(cmds...)

	case behindMsg:
		m.behind[msg.key] = msg.n
		return m, nil

	case statsDataMsg:
		if m.stats == nil || msg.id != m.stats.id {
			return m, nil
		}
		m.stats.loading = false
		m.stats.err = msg.err
		if msg.ov != nil {
			m.stats.ov = msg.ov
			m.states[msg.srvIdx] = fleet.State{Server: m.servers[msg.srvIdx], Overview: msg.ov}
			return m, m.fetchBehind(msg.ov)
		}
		return m, nil

	case backMsg:
		m.screen, m.hist = scrApps, nil
		if msg.changed {
			m.loading[m.srv] = true
			return m, m.loadServer(m.srv, false)
		}
		return m, nil

	case tea.KeyMsg:
		if msg.String() == "ctrl+c" && !(m.screen == scrHistory && m.hist.mode == hEdit) {
			return m, tea.Quit
		}
		switch m.screen {
		case scrHistory:
			if msg.String() == "q" && m.hist.mode == hList {
				return m, tea.Quit
			}
			return m, m.hist.update(msg)
		case scrStats:
			return m.keyStats(msg)
		case scrApps:
			return m.keyApps(msg)
		default:
			return m.keyServers(msg)
		}
	}
	if m.hist != nil {
		return m, m.hist.update(msg)
	}
	return m, nil
}

// autoRoute opens the cwd repo's app once, if the user hasn't navigated yet.
func (m *Model) autoRoute(idx int) tea.Cmd {
	if m.routed || m.repo == "" || m.screen == scrHistory {
		return nil
	}
	apps := fleet.ForRepo([]fleet.State{m.states[idx]}, m.repo)
	if len(apps) == 0 {
		return nil
	}
	m.routed = true
	m.srv = idx
	return m.openHistory(apps[0])
}

func (m *Model) openHistory(a *config.App) tea.Cmd {
	m.histSeq++
	var cur map[string]vps.Container
	if st, ok := m.states[m.srv]; ok && st.Overview != nil {
		cur = st.Overview.Deployed(a.Name)
	}
	m.hist = newHistory(m.histSeq, a, cur, m.width, m.height)
	m.screen = scrHistory
	return m.hist.init()
}

func (m Model) currentApps() []*config.App {
	if st, ok := m.states[m.srv]; ok && st.Overview != nil {
		return st.Overview.Apps
	}
	return nil
}

func (m *Model) openStats(idx int, from screen) tea.Cmd {
	m.statsSeq++
	var ov *vps.Overview
	if st, ok := m.states[idx]; ok && st.Err == nil {
		ov = st.Overview
	}
	m.srv = idx
	m.stats = newServerStats(m.statsSeq, idx, m.servers[idx], ov, from)
	m.screen = scrStats
	return m.stats.load()
}

func (m Model) keyStats(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch k.String() {
	case "q":
		return m, tea.Quit
	case "esc", "backspace", "left", "h":
		from := m.stats.from
		m.stats = nil
		m.screen = from
		return m, nil
	case "a", "enter":
		if m.stats.from == scrServers {
			m.stats = nil
			m.appCur = 0
			m.screen = scrApps
			return m, nil
		}
	case "up", "k":
		m.stats.offset = max(0, m.stats.offset-1)
	case "down", "j":
		m.stats.offset++
	case "g", "home":
		m.stats.offset = 0
	case "r":
		m.stats.loading = true
		return m, m.stats.load()
	}
	return m, nil
}

func (m Model) keyServers(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch k.String() {
	case "q", "esc":
		return m, tea.Quit
	case "up", "k":
		m.srvCur = max(0, m.srvCur-1)
	case "down", "j":
		m.srvCur = min(len(m.servers)-1, m.srvCur+1)
	case "enter", "right", "l":
		m.routed = true
		m.srv, m.appCur, m.screen = m.srvCur, 0, scrApps
	case "i":
		m.routed = true
		cmd := m.openStats(m.srvCur, scrServers)
		return m, cmd
	case "r":
		var cmds []tea.Cmd
		for i := range m.servers {
			m.loading[i] = true
			cmds = append(cmds, m.loadServer(i, false))
		}
		return m, tea.Batch(cmds...)
	}
	return m, nil
}

func (m Model) keyApps(k tea.KeyMsg) (tea.Model, tea.Cmd) {
	apps := m.currentApps()
	switch k.String() {
	case "q":
		return m, tea.Quit
	case "esc", "backspace", "left", "h":
		if len(m.servers) > 1 {
			m.routed = true
			m.screen = scrServers
			return m, nil
		}
		if k.String() == "esc" {
			return m, tea.Quit
		}
	case "up", "k":
		m.appCur = max(0, m.appCur-1)
	case "down", "j":
		m.appCur = max(0, min(len(apps)-1, m.appCur+1))
	case "enter", "right", "l":
		if m.appCur < len(apps) {
			m.routed = true
			cmd := m.openHistory(apps[m.appCur])
			return m, cmd
		}
	case "i":
		m.routed = true
		cmd := m.openStats(m.srv, scrApps)
		return m, cmd
	case "o":
		m.showOthers = !m.showOthers
	case "r":
		m.loading[m.srv] = true
		return m, m.loadServer(m.srv, false)
	}
	return m, nil
}

// ---- views ----

func (m Model) View() string {
	if m.width == 0 {
		return ""
	}
	switch m.screen {
	case scrHistory:
		return m.hist.view(m.spin.View())
	case scrStats:
		return m.stats.view(m.spin.View(), m.width, m.height)
	case scrApps:
		return m.viewApps()
	}
	return m.viewServers()
}

func (m Model) viewServers() string {
	var b strings.Builder
	side := m.bannerSide()
	bw, bh := bannerSize(side)
	// art + blank + one line per server + blank + help
	if m.width >= bw && m.height >= bh+len(m.servers)+3 {
		b.WriteString(banner(side) + "\n")
	} else {
		b.WriteString(sTitle.Render("scarlet") + sDim.Render(" › servers") + "\n\n")
	}
	for i, s := range m.servers {
		cur := "  "
		name := pad(s.Name, 16)
		if i == m.srvCur {
			cur, name = sTitle.Render("› "), sSel.Render(name)
		}
		info := ""
		st, ok := m.states[i]
		switch {
		case !ok:
			info = m.spin.View()
		case st.Err != nil:
			info = sRed.Render("unreachable: " + truncate(st.Err.Error(), 60))
		case st.Overview.NotSetUp:
			info = sYellow.Render("not set up. Run `scarlet server setup " + s.Name + "`")
		default:
			running := 0
			for _, c := range st.Overview.Containers {
				if c.Running() {
					running++
				}
			}
			info = plural(len(st.Overview.Apps), "app") + sDim.Render(" · ") + fmt.Sprintf("%d running", running)
			if health := HostHealthCompact(st.Overview.Host); health != "" {
				info += "   " + health
			}
		}
		line := cur + name + sDim.Render(pad(s.Server.String(), 24)) + info
		b.WriteString(truncateStyled(line, m.width) + "\n")
	}
	b.WriteString("\n" + sDim.Render(" enter open · i server stats · r refresh · q quit"))
	return b.String()
}

// bannerSide is the text beside the banner art: name, tagline, live totals.
func (m Model) bannerSide() []string {
	apps, running, loaded := 0, 0, 0
	for _, st := range m.states {
		if st.Err != nil || st.Overview == nil {
			continue
		}
		loaded++
		apps += len(st.Overview.Apps)
		for _, c := range st.Overview.Containers {
			if c.Running() {
				running++
			}
		}
	}
	stats := plural(len(m.servers), "server")
	if loaded > 0 {
		stats += " · " + plural(apps, "app") + fmt.Sprintf(" · %d running", running)
	}
	if loaded < len(m.servers) && len(m.states) < len(m.servers) {
		stats += " " + m.spin.View()
	}
	return []string{
		sTitle.Render("scarlet"),
		sDim.Render("build every commit, deploy any of them"),
		sDim.Render(stats),
	}
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func (m Model) appsBody() string {
	var b strings.Builder
	s := m.servers[m.srv]
	b.WriteString(sTitle.Render("scarlet") + sDim.Render(" › ") + sSel.Render(s.Name) + sDim.Render("  "+s.Server.String()))
	if st, ok := m.states[m.srv]; ok && st.Overview != nil {
		switch st.Overview.Proxy {
		case vps.ProxySystem:
			b.WriteString(sDim.Render(" · server's Caddy"))
		case vps.ProxyScarlet:
			b.WriteString(sDim.Render(" · scarlet Caddy"))
		case vps.ProxyNone:
			b.WriteString(sDim.Render(" · no proxy (host ports)"))
		}
	}
	if m.loading[m.srv] {
		b.WriteString("  " + m.spin.View())
	}
	b.WriteString("\n")

	st, ok := m.states[m.srv]
	if ok && st.Err == nil && st.Overview != nil && st.Overview.Host.HasHost() {
		b.WriteString(HostHealthBar(st.Overview.Host, m.width) + "\n")
	}
	b.WriteString("\n")

	switch {
	case !ok:
		return b.String()
	case st.Err != nil:
		b.WriteString(sRed.Render(" Can't reach "+s.Name+": "+st.Err.Error()) + "\n")
		return b.String() + "\n" + sDim.Render(" r retry · q quit")
	case st.Overview.NotSetUp:
		b.WriteString(sYellow.Render(" This server isn't set up for scarlet yet. Run: scarlet server setup "+s.Name) + "\n\n")
	}
	ov := st.Overview

	nameW := 20
	colW := max(24, (m.width-nameW-5)/2)
	b.WriteString(sDim.Render("   "+pad("APP", nameW)+pad("STAGING", colW+1)+"PRODUCTION") + "\n")
	if len(ov.Apps) == 0 {
		b.WriteString(sDim.Render("   No apps yet. cd into a project and run `scarlet init`.") + "\n")
	}
	for i, a := range ov.Apps {
		dep := ov.Deployed(a.Name)
		cur, name := "  ", pad(truncate(a.Name, nameW-1), nameW)
		if i == m.appCur {
			cur, name = sTitle.Render("› "), sSel.Render(name)
		}
		line1 := cur + " " + name
		line2 := "   " + sDim.Render(pad(truncate(a.Repo, nameW-1), nameW))
		staging, hasStaging := dep[config.Staging]
		for _, env := range []string{config.Staging, config.Production} {
			if _, ok := a.Environments[env]; !ok {
				line1 += pad(sDim.Render("—"), colW+1)
				line2 += pad("", colW+1)
				continue
			}
			c, ok := dep[env]
			if !ok {
				line1 += pad(sDim.Render("○ not deployed"), colW+1)
				line2 += pad("", colW+1)
				continue
			}
			behind := -1
			if n, ok := m.behind[behindKey(a, env, c.SHA)]; ok {
				behind = n
			}
			same := env == config.Production && hasStaging && staging.SHA == c.SHA
			meta := deployMeta(c, behind, same)
			if mem, _, _ := strings.Cut(c.Mem, " /"); mem != "" {
				meta += sDim.Render(" · " + mem)
			}
			line1 += pad(dot(c.Running())+" "+truncate(deployTitle(c), colW-3), colW+1)
			line2 += pad("  "+truncateStyled(meta, colW-3), colW+1)
		}
		b.WriteString(line1 + "\n" + line2 + "\n")
	}
	for _, e := range ov.BadConfigs {
		b.WriteString(sRed.Render("   bad app.yaml: "+e) + "\n")
	}

	if n := len(ov.Others); n > 0 {
		b.WriteString("\n")
		if m.showOthers {
			b.WriteString(sDim.Render("   OTHER CONTAINERS (not managed by scarlet)") + "\n")
			for _, o := range ov.Others {
				mem, _, _ := strings.Cut(o.Mem, " /")
				b.WriteString("   " + dot(o.State == "running") + " " + pad(truncate(o.Name, 28), 29) +
					sDim.Render(pad(truncate(o.Image, 30), 31)+truncate(o.Status, 24)+"  "+mem) + "\n")
			}
		} else {
			b.WriteString(sDim.Render(fmt.Sprintf("   + %s on this server not managed by scarlet (o to show)", plural(n, "other container"))) + "\n")
		}
	}

	back := "esc quit"
	if len(m.servers) > 1 {
		back = "esc servers"
	}
	b.WriteString("\n" + sDim.Render(truncate(" enter open · i server stats · o other containers · r refresh · "+back+" · q quit", m.width)))
	return b.String()
}

// truncateStyled shortens text that may contain ANSI styles.
func truncateStyled(s string, n int) string {
	if lipgloss.Width(s) <= n {
		return s
	}
	return lipgloss.NewStyle().MaxWidth(n).Render(s)
}

// viewApps adds the banner on top when the apps screen is the home screen
// (only one server, so the servers list is skipped) and there's room for it.
func (m Model) viewApps() string {
	body := m.appsBody()
	if len(m.servers) != 1 {
		return body
	}
	side := m.bannerSide()
	bw, bh := bannerSize(side)
	if m.width >= bw && m.height >= bh+1+strings.Count(body, "\n")+1 {
		return banner(side) + "\n" + body
	}
	return body
}
