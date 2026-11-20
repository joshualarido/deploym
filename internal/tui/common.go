package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"

	"scarlet/internal/config"
	"scarlet/internal/gh"
	"scarlet/internal/vps"
)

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
	sSHA     = lipgloss.NewStyle().Foreground(cDim)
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

func envLabel(env string) string {
	switch env {
	case config.Staging:
		return "STAGING"
	case config.Production:
		return "PRODUCTION"
	}
	return strings.ToUpper(env)
}

func dot(running bool) string {
	if running {
		return sGreen.Render("●")
	}
	return sRed.Render("●")
}

// behindText explains how fresh a deploy is relative to main.
func behindText(n int, sameAsStaging bool) string {
	var parts []string
	switch {
	case n == 0:
		parts = append(parts, sGreen.Render("latest"))
	case n > 0:
		parts = append(parts, sYellow.Render(fmt.Sprintf("%d behind main", n)))
	}
	if sameAsStaging {
		parts = append(parts, sDim.Render("same as staging"))
	}
	return strings.Join(parts, sDim.Render(" · "))
}

// deployMeta is "2h ago · 3 behind main · by calvin" (most useful first, so
// narrow terminals truncate the least important part).
func deployMeta(c vps.Container, behind int, sameAsStaging bool) string {
	parts := []string{}
	if a := ago(c.DeployedAt); a != "" {
		parts = append(parts, sDim.Render(a+" ago"))
	}
	if !c.Running() {
		parts = append(parts, sRed.Render(c.State))
	}
	if b := behindText(behind, sameAsStaging); b != "" {
		parts = append(parts, b)
	}
	if c.DeployedBy != "" {
		parts = append(parts, sDim.Render("by "+c.DeployedBy))
	}
	return strings.Join(parts, sDim.Render(" · "))
}

func deployTitle(c vps.Container) string {
	if c.Message != "" {
		return c.Message
	}
	return "commit " + gh.Short(c.SHA)
}

// AppsTable renders the `scarlet apps` listing.
func AppsTable(ov *vps.Overview, showOthers bool) string {
	var b strings.Builder
	head := fmt.Sprintf(" %-18s %-11s %-38s %-14s %-10s %-26s %s", "APP", "ENV", "RUNNING", "DEPLOYED", "BY", "URL", "MEM")
	b.WriteString(sDim.Render(head) + "\n")
	if len(ov.Apps) == 0 {
		b.WriteString(sDim.Render(" no apps yet. Run `scarlet init` inside a project") + "\n")
	}
	for _, a := range ov.Apps {
		dep := ov.Deployed(a.Name)
		for i, env := range a.EnvNames() {
			name := ""
			if i == 0 {
				name = a.Name
			}
			url := a.Environments[env].URL(a.Server.Host)
			url = strings.TrimPrefix(url, "https://")
			c, ok := dep[env]
			if !ok {
				b.WriteString(fmt.Sprintf(" %-18s %-11s %s\n", truncate(name, 18), env, sDim.Render("○ not deployed")))
				continue
			}
			mem, _, _ := strings.Cut(c.Mem, " /")
			b.WriteString(fmt.Sprintf(" %-18s %-11s %s %s %s %-14s %-10s %-26s %s\n",
				truncate(name, 18), env, dot(c.Running()), pad(truncate(deployTitle(c), 27), 27), sSHA.Render(gh.Short(c.SHA)),
				ago(c.DeployedAt)+" ago", truncate(c.DeployedBy, 10), truncate(url, 26), mem))
		}
	}
	for _, e := range ov.BadConfigs {
		b.WriteString(sRed.Render(" bad app.yaml: "+e) + "\n")
	}
	if showOthers && len(ov.Others) > 0 {
		b.WriteString("\n" + sDim.Render(" other containers") + "\n")
		for _, o := range ov.Others {
			mem, _, _ := strings.Cut(o.Mem, " /")
			b.WriteString(fmt.Sprintf(" %-30s %-30s %s %-22s %s\n", truncate(o.Name, 30), truncate(o.Image, 30),
				dot(o.State == "running"), truncate(o.Status, 22), mem))
		}
	}
	return b.String()
}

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
		return "<1m"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	case d < 60*24*time.Hour:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
	return fmt.Sprintf("%dmo", int(d.Hours()/24/30))
}
