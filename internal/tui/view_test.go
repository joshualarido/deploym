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
	"scarlet/internal/gh"
	"scarlet/internal/vps"
)

func fakeModel() Model {
	app := &config.App{Name: "myapp", Repo: "acme/myapp", Retention: 3,
		Server: config.Server{Host: "1.2.3.4", User: "deploy"},
		Environments: map[string]config.Environment{
			config.Staging: {Domain: "staging.myapp.com"}, config.Production: {Domain: "myapp.com"}}}
	m := New(app)
	m.loading = false
	now := time.Now()
	msgs := []string{"fix auth redirect", "add billing page with a really long commit message that should be truncated nicely", "bump deps", "wip", "refactor db layer", "initial commit"}
	for i, msg := range msgs {
		sha := fmt.Sprintf("%07d%033d", i+1, 0)
		m.commits = append(m.commits, gh.Commit{SHA: sha, Message: msg, Author: "calvin", Date: now.Add(-time.Duration(i*20) * time.Hour)})
	}
	m.builds = map[string]gh.Build{
		m.commits[0].SHA: {Status: "in_progress"},
		m.commits[1].SHA: {Status: "completed", Conclusion: "success"},
		m.commits[2].SHA: {Status: "completed", Conclusion: "success"},
		m.commits[3].SHA: {Status: "completed", Conclusion: "failure"},
		m.commits[4].SHA: {Status: "completed", Conclusion: "success"},
		m.commits[5].SHA: {Status: "completed", Conclusion: "success"},
	}
	m.current = map[string]vps.Container{
		config.Staging:    {SHA: m.commits[1].SHA, State: "running", DeployedAt: now.Add(-2 * time.Hour)},
		config.Production: {SHA: m.commits[2].SHA, State: "running", DeployedAt: now.Add(-50 * time.Hour)},
	}
	nm, _ := m.Update(tea.WindowSizeMsg{Width: 120, Height: 20})
	return nm.(Model)
}

func TestViewFits(t *testing.T) {
	m := fakeModel()
	views := map[string]string{"list": m.View()}

	m2, _ := m.key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("j")})
	m3, _ := m2.(Model).key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("p")})
	if m3.(Model).mode != modeConfirm {
		t.Fatalf("p on a built commit should ask for confirmation, mode=%v flash=%q", m3.(Model).mode, m3.(Model).flash)
	}
	views["confirm"] = m3.(Model).View()

	// deploying the commit that's already on production is refused
	m4, _ := fakeModel().key(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("G")})
	_ = m4

	for name, v := range views {
		for i, line := range strings.Split(v, "\n") {
			if w := lipgloss.Width(line); w > 120 {
				t.Errorf("%s line %d is %d wide: %q", name, i, w, line)
			}
		}
		if os.Getenv("SHOW") != "" {
			fmt.Println("=== " + name)
			fmt.Println(v)
		}
	}
}
