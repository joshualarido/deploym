package check

import (
	"fmt"
	"io"
	"strings"

	"github.com/charmbracelet/lipgloss"
)

var (
	sOK   = lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
	sErr  = lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
	sWarn = lipgloss.NewStyle().Foreground(lipgloss.Color("11"))
	sDim  = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
)

// Print writes the report for people: one line per check, then details and
// a hint for anything that didn't pass.
func (r *Report) Print(w io.Writer) {
	fmt.Fprintln(w)
	for _, c := range r.Checks {
		var mark string
		switch c.Status {
		case Pass:
			mark = sOK.Render("✓")
		case Fail:
			mark = sErr.Render("✗")
		case Warn:
			mark = sWarn.Render("!")
		default:
			mark = sDim.Render("–")
		}
		first, rest, _ := strings.Cut(c.Message, "\n")
		label := fmt.Sprintf("%-10s", c.ID)
		if c.Status == Skip {
			fmt.Fprintln(w, " "+mark+" "+sDim.Render(label+" skipped: "+first))
			continue
		}
		fmt.Fprintln(w, " "+mark+" "+sDim.Render(label)+" "+first)
		for _, l := range strings.Split(rest, "\n") {
			if l = strings.TrimRight(l, " "); l != "" {
				fmt.Fprintln(w, sDim.Render(l))
			}
		}
		if c.Hint != "" && c.Status != Pass {
			fmt.Fprintln(w, sDim.Render("   → "+c.Hint))
		}
	}
	fmt.Fprintln(w)
	if r.OK {
		health := r.Health
		if health == "" {
			health = "none"
		}
		fmt.Fprintln(w, sOK.Render("✓ ")+fmt.Sprintf("Ready for scarlet (port %d, health %s)", r.Port, health))
	}
}

// Failed returns the IDs of failed checks.
func (r *Report) Failed() []string {
	var ids []string
	for _, c := range r.Checks {
		if c.Status == Fail {
			ids = append(ids, c.ID)
		}
	}
	return ids
}
