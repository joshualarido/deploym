package tui

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"scarlet/internal/config"
	"scarlet/internal/fleet"
	"scarlet/internal/gh"
	"scarlet/internal/vps"
)

func sha(i int) string { return fmt.Sprintf("%07d%033d", i, 0) }

func fixture() Model {
	now := time.Now()
	srvA := fleet.Server{Name: "prod-1", Server: config.Server{Host: "1.2.3.4", User: "deploy"}}
	srvB := fleet.Server{Name: "prod-2", Server: config.Server{Host: "5.6.7.8", User: "root"}}
	mk := func(name, repo string) *config.App {
		return &config.App{Name: name, Repo: repo, Branch: "main", Retention: 20, Server: srvA.Server, ServerName: srvA.Name,
			Environments: map[string]config.Environment{config.Staging: {Domain: "staging." + name + ".com"}, config.Production: {Domain: name + ".com"}}}
	}
	apps := []*config.App{mk("cliproxyapi", "acme/CliProxyAPI"), mk("blog", "acme/blog"), mk("api", "acme/api")}
	ov := &vps.Overview{Apps: apps, Containers: []vps.Container{
		{App: "cliproxyapi", Env: "staging", SHA: sha(1), State: "running", Message: "fix auth redirect loop on token refresh", DeployedBy: "calvin", DeployedAt: now.Add(-2 * time.Hour), Mem: "84MiB / 3.8GiB"},
		{App: "cliproxyapi", Env: "production", SHA: sha(3), State: "running", Message: "bump deps", DeployedBy: "rina", DeployedAt: now.Add(-50 * time.Hour), Mem: "91MiB / 3.8GiB"},
		{App: "blog", Env: "staging", SHA: sha(9), State: "running", Message: "new post layout", DeployedBy: "rina", DeployedAt: now.Add(-24 * time.Hour)},
		{App: "blog", Env: "production", SHA: sha(9), State: "running", Message: "new post layout", DeployedBy: "rina", DeployedAt: now.Add(-20 * time.Hour)},
		{App: "api", Env: "production", SHA: sha(7), State: "exited", Message: "add rate limits", DeployedBy: "calvin", DeployedAt: now.Add(-120 * time.Hour)},
	}, Others: []vps.Other{{Name: "postgres", Image: "postgres:16", State: "running", Status: "Up 3 weeks"}}}

	m := New([]fleet.Server{srvA, srvB}, "")
	m.states[0] = fleet.State{Server: srvA, Overview: ov}
	m.states[1] = fleet.State{Server: srvB, Err: fmt.Errorf("ssh connection failed: timeout")}
	m.loading = map[int]bool{}
	m.behind[behindKey(apps[0], "staging", sha(1))] = 0
	m.behind[behindKey(apps[0], "production", sha(3))] = 3
	m.behind[behindKey(apps[1], "staging", sha(9))] = 0
	m.behind[behindKey(apps[1], "production", sha(9))] = 0
	m.behind[behindKey(apps[2], "production", sha(7))] = 12
	nm, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 24})
	return nm.(Model)
}

func press(m Model, keys ...string) Model {
	for _, k := range keys {
		var msg tea.KeyMsg
		switch k {
		case "enter":
			msg = tea.KeyMsg{Type: tea.KeyEnter}
		case "esc":
			msg = tea.KeyMsg{Type: tea.KeyEsc}
		default:
			msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		}
		nm, _ := m.Update(msg)
		m = nm.(Model)
	}
	return m
}

func TestScreens(t *testing.T) {
	m := fixture()
	views := map[string]string{"1-servers": m.View()}

	m = press(m, "enter")
	if m.screen != scrApps {
		t.Fatalf("enter on servers should open apps, got %v", m.screen)
	}
	views["2-apps"] = m.View()
	views["3-apps-others"] = press(m, "o").View()

	m = press(m, "enter")
	if m.screen != scrHistory || m.hist.app.Name != "cliproxyapi" {
		t.Fatalf("enter on apps should open history")
	}
	// simulate the history load
	now := time.Now()
	var commits []gh.Commit
	for i, msg := range []string{"fix auth redirect loop on token refresh", "add retry to upstream calls", "bump deps", "wip"} {
		commits = append(commits, gh.Commit{SHA: sha(i + 1), Message: msg, Author: "calvin", Date: now.Add(-time.Duration(i*20) * time.Hour)})
	}
	m.hist.update(hDataMsg{id: m.hist.id, commits: commits, builds: map[string]gh.Build{
		sha(1): {Status: "completed", Conclusion: "success"}, sha(2): {Status: "in_progress"},
		sha(3): {Status: "completed", Conclusion: "success"}, sha(4): {Status: "completed", Conclusion: "failure"}},
		current: m.states[0].Overview.Deployed("cliproxyapi")})
	views["4-history"] = m.View()

	if m = press(m, "esc"); m.screen != scrHistory {
		// esc returns a backMsg command; feed it through
	}
	nm, _ := m.Update(backMsg{})
	m = nm.(Model)
	if m.screen != scrApps {
		t.Fatalf("back should return to apps")
	}
	if m = press(m, "esc"); m.screen != scrServers {
		t.Fatalf("esc on apps with 2 servers should go to servers")
	}

	for name, v := range views {
		for i, line := range strings.Split(v, "\n") {
			if w := lipgloss.Width(line); w > 120 {
				t.Errorf("%s line %d is %d wide: %q", name, i, w, line)
			}
		}
		if os.Getenv("SHOW") != "" {
			fmt.Println("=== " + name + "\n" + v)
		}
	}
}

func TestAutoRouteToRepoApp(t *testing.T) {
	m := fixture()
	m.repo = "ACME/cliproxyapi" // case-insensitive match
	m.routed = false
	cmd := m.autoRoute(0)
	if cmd == nil || m.screen != scrHistory || m.hist.app.Name != "cliproxyapi" {
		t.Fatalf("should jump to the cwd repo's app")
	}
}

func TestServersBanner(t *testing.T) {
	m := fixture()
	nm, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	m = nm.(Model)
	v := m.View()
	if !strings.Contains(v, "⣿") || !strings.Contains(v, "build every commit") {
		t.Fatalf("tall terminal should show the banner:\n%s", v)
	}
	for i, line := range strings.Split(v, "\n") {
		if w := lipgloss.Width(line); w > 120 {
			t.Errorf("line %d is %d wide", i, w)
		}
	}
	if os.Getenv("SHOW") != "" {
		fmt.Println(v)
	}
	// short terminal falls back to the one-line header
	nm, _ = m.Update(tea.WindowSizeMsg{Width: 120, Height: 20})
	if v := nm.(Model).View(); strings.Contains(v, "⣿") {
		t.Fatalf("short terminal should hide the banner")
	}
}

func TestSingleServerBanner(t *testing.T) {
	f := fixture()
	m := New(f.servers[:1], "")
	m.states[0] = f.states[0]
	m.loading = map[int]bool{}
	nm, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 45})
	v := nm.(Model).View()
	if !strings.Contains(v, "⣿") || !strings.Contains(v, "cliproxyapi") {
		t.Fatalf("single-server home should show banner above apps:\n%s", v)
	}
}
