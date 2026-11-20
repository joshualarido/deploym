// Package editor is a small nano-style text editor for editing files that
// live on a server (env files), usable on its own or inside the TUI.
package editor

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/charmbracelet/bubbles/textarea"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

var (
	sBar   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(lipgloss.Color("204"))
	sKey   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("0")).Background(lipgloss.Color("7"))
	sDim   = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	sWarn  = lipgloss.NewStyle().Foreground(lipgloss.Color("11"))
	sError = lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
	sOK    = lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
)

// SaveFunc stores the content (e.g. uploads it to the server).
type SaveFunc func(content string) error

type state int

const (
	editing state = iota
	saving
	askQuit // modified buffer, ctrl+x pressed: save first?
	closed
)

// Model is the editor. Embed it with Update/View, or run it with Run.
type Model struct {
	title string
	ta    textarea.Model
	save  SaveFunc

	saved    string // content as last stored
	state    state
	quitting bool // close once the current save succeeds
	status   string
	statusSt lipgloss.Style
	force    bool // next ctrl+s saves despite warnings
	clip     []string
	clipLive bool // consecutive ctrl+k presses append to the clipboard

	width, height int

	// Saved reports whether anything was stored during this session.
	Saved bool
}

type savedMsg struct {
	content string
	err     error
}

// New starts an editor on content; save is called on ctrl+s.
func New(title, content string, save SaveFunc) *Model {
	ta := textarea.New()
	ta.ShowLineNumbers = true
	ta.Prompt = ""
	ta.CharLimit = 0
	ta.MaxHeight = 0
	ta.MaxWidth = 0
	ta.FocusedStyle.CursorLine = lipgloss.NewStyle()
	ta.FocusedStyle.LineNumber = sDim
	ta.FocusedStyle.CursorLineNumber = lipgloss.NewStyle().Foreground(lipgloss.Color("204"))
	ta.KeyMap.DeleteAfterCursor.SetKeys()  // ctrl+k is cut line here
	ta.KeyMap.DeleteBeforeCursor.SetKeys() // ctrl+u is paste here
	ta.KeyMap.DeleteWordBackward.SetKeys("alt+backspace")
	ta.Focus() // before moving: an unfocused textarea ignores keys
	ta.SetValue(content)
	moveToTop(&ta)
	return &Model{title: title, ta: ta, save: save, saved: content, width: 80, height: 24,
		status: "ctrl+s saves to the server · ctrl+x exits", statusSt: sDim}
}

// Closed reports whether the user exited the editor.
func (m *Model) Closed() bool { return m.state == closed }

// Value is the current buffer.
func (m *Model) Value() string { return m.ta.Value() }

func (m *Model) modified() bool { return m.ta.Value() != m.saved }

func (m *Model) Init() tea.Cmd { return textarea.Blink }

func (m *Model) SetSize(w, h int) {
	m.width, m.height = w, h
	m.ta.SetWidth(max(10, w))
	m.ta.SetHeight(max(1, h-3)) // title bar, status line, help line
}

func (m *Model) Update(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.SetSize(msg.Width, msg.Height)
		return nil
	case savedMsg:
		m.state = editing
		if msg.err != nil {
			m.quitting = false
			m.setStatus("Save failed: "+msg.err.Error(), sError)
			return nil
		}
		m.Saved, m.saved = true, msg.content
		if m.quitting {
			m.state = closed
			return nil
		}
		m.setStatus("Saved to the server", sOK)
		return nil
	case tea.KeyMsg:
		return m.key(msg)
	}
	var cmd tea.Cmd
	m.ta, cmd = m.ta.Update(msg)
	return cmd
}

func (m *Model) key(k tea.KeyMsg) tea.Cmd {
	s := k.String()
	switch m.state {
	case saving, closed:
		return nil
	case askQuit:
		switch s {
		case "y", "Y":
			m.quitting = true
			return m.doSave()
		case "n", "N":
			m.state = closed
		case "esc", "ctrl+c":
			m.state = editing
			m.setStatus("Cancelled", sDim)
		}
		return nil
	}

	if s != "ctrl+k" {
		m.clipLive = false
	}
	if s != "ctrl+s" {
		m.force = false
	}
	switch s {
	case "ctrl+s", "ctrl+o":
		return m.doSave()
	case "ctrl+x", "ctrl+q":
		if !m.modified() {
			m.state = closed
			return nil
		}
		m.state = askQuit
		return nil
	case "ctrl+c":
		li := m.ta.LineInfo()
		m.setStatus(fmt.Sprintf("line %d/%d, col %d", m.ta.Line()+1, m.ta.LineCount(), li.ColumnOffset+1), sDim)
		return nil
	case "ctrl+k":
		m.cutLine()
		return nil
	case "ctrl+u":
		m.paste()
		return nil
	case "pgup":
		for range m.ta.Height() {
			m.ta.CursorUp()
		}
		return nil
	case "pgdown":
		for range m.ta.Height() {
			m.ta.CursorDown()
		}
		return nil
	}
	var cmd tea.Cmd
	m.ta, cmd = m.ta.Update(k)
	return cmd
}

func (m *Model) doSave() tea.Cmd {
	content := m.ta.Value()
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	if !m.force {
		if w := Lint(content); w != "" {
			m.force = true
			m.quitting = false
			if m.state == askQuit {
				m.state = editing
			}
			m.setStatus(w+" · ctrl+s again to save anyway", sWarn)
			return nil
		}
	}
	m.force = false
	m.state = saving
	m.setStatus("Saving…", sDim)
	save := m.save
	buf := m.ta.Value()
	return func() tea.Msg { return savedMsg{buf, save(content)} }
}

func (m *Model) setStatus(s string, st lipgloss.Style) { m.status, m.statusSt = s, st }

// cutLine removes the cursor's line into the clipboard (nano's ctrl+k).
func (m *Model) cutLine() {
	lines := strings.Split(m.ta.Value(), "\n")
	row := m.ta.Line()
	if row >= len(lines) {
		return
	}
	if !m.clipLive {
		m.clip = nil
	}
	m.clipLive = true
	m.clip = append(m.clip, lines[row])
	lines = append(lines[:row], lines[row+1:]...)
	if len(lines) == 0 {
		lines = []string{""}
	}
	m.ta.SetValue(strings.Join(lines, "\n"))
	moveToRow(&m.ta, min(row, len(lines)-1))
}

// paste inserts the clipboard above the cursor's line (nano's ctrl+u).
func (m *Model) paste() {
	if len(m.clip) == 0 {
		return
	}
	lines := strings.Split(m.ta.Value(), "\n")
	row := m.ta.Line()
	out := append([]string{}, lines[:row]...)
	out = append(out, m.clip...)
	out = append(out, lines[row:]...)
	m.ta.SetValue(strings.Join(out, "\n"))
	moveToRow(&m.ta, row+len(m.clip))
}

func moveToTop(ta *textarea.Model) {
	*ta, _ = ta.Update(tea.KeyMsg{Type: tea.KeyCtrlHome})
}

func moveToRow(ta *textarea.Model, row int) {
	moveToTop(ta)
	for i := 0; ta.Line() < row && i < 100000; i++ {
		ta.CursorDown()
	}
	ta.CursorStart()
}

func (m *Model) View() string {
	mod := ""
	if m.modified() {
		mod = "  [modified]"
	}
	title := " scarlet edit  " + m.title + mod
	bar := sBar.Render(pad(title, m.width))

	status := " " + m.status
	if m.state == askQuit {
		status = sWarn.Render(" Save changes to the server before leaving?") + sDim.Render("  y yes · n discard · esc cancel")
	} else {
		status = m.statusSt.Render(truncate(status, m.width))
	}

	help := []string{"^S", "Save", "^X", "Exit", "^K", "Cut line", "^U", "Paste", "^C", "Position"}
	var hb strings.Builder
	for i := 0; i < len(help); i += 2 {
		hb.WriteString(sKey.Render(help[i]) + " " + help[i+1] + "   ")
	}
	return bar + "\n" + m.ta.View() + "\n" + status + "\n" + strings.TrimRight(hb.String(), " ")
}

var envLine = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]*=`)

// Lint returns a warning for the first line Docker's --env-file would
// misread, or "" if every line is a comment, blank or KEY=value.
func Lint(content string) string {
	for i, l := range strings.Split(content, "\n") {
		t := strings.TrimSpace(l)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		if strings.HasPrefix(t, "export ") {
			return fmt.Sprintf("line %d: drop the “export ” prefix, Docker doesn't strip it", i+1)
		}
		if !envLine.MatchString(l) {
			return fmt.Sprintf("line %d isn't KEY=value", i+1)
		}
	}
	return ""
}

func pad(s string, w int) string {
	if n := lipgloss.Width(s); n < w {
		return s + strings.Repeat(" ", w-n)
	}
	return s
}

func truncate(s string, w int) string {
	r := []rune(s)
	if w <= 0 || len(r) <= w {
		return s
	}
	return string(r[:max(0, w-1)]) + "…"
}

// program wraps Model as a tea.Model for standalone use.
type program struct{ m *Model }

func (p program) Init() tea.Cmd { return p.m.Init() }
func (p program) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	cmd := p.m.Update(msg)
	if p.m.Closed() {
		return p, tea.Quit
	}
	return p, cmd
}
func (p program) View() string {
	if p.m.Closed() {
		return ""
	}
	return p.m.View()
}

// Run opens the editor full screen and returns once the user exits.
// It reports whether anything was saved.
func Run(title, content string, save SaveFunc) (bool, error) {
	m := New(title, content, save)
	if _, err := tea.NewProgram(program{m}, tea.WithAltScreen()).Run(); err != nil {
		return m.Saved, err
	}
	return m.Saved, nil
}
