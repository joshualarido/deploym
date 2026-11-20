package editor

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func press(m *Model, keys ...string) {
	for _, k := range keys {
		var msg tea.KeyMsg
		switch k {
		case "ctrl+s":
			msg = tea.KeyMsg{Type: tea.KeyCtrlS}
		case "ctrl+x":
			msg = tea.KeyMsg{Type: tea.KeyCtrlX}
		case "ctrl+k":
			msg = tea.KeyMsg{Type: tea.KeyCtrlK}
		case "ctrl+u":
			msg = tea.KeyMsg{Type: tea.KeyCtrlU}
		case "down":
			msg = tea.KeyMsg{Type: tea.KeyDown}
		case "enter":
			msg = tea.KeyMsg{Type: tea.KeyEnter}
		default:
			msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		}
		cmd := m.Update(msg)
		if k == "ctrl+s" || k == "y" { // only these return a save; others may be a blink timer
			run(m, cmd)
		}
	}
}

// run executes cmd synchronously and feeds back a savedMsg (ignores blink etc.).
func run(m *Model, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	if msg, ok := cmd().(savedMsg); ok {
		m.Update(msg)
	}
}

func newTest(content string) (*Model, *[]string) {
	var saves []string
	m := New("t", content, func(c string) error { saves = append(saves, c); return nil })
	m.SetSize(80, 24)
	return m, &saves
}

func TestSaveAndExit(t *testing.T) {
	m, saves := newTest("A=1\n")
	press(m, "B", "=", "2", "enter", "ctrl+s")
	if len(*saves) != 1 || (*saves)[0] != "B=2\nA=1\n" {
		t.Fatalf("saves = %q", *saves)
	}
	press(m, "ctrl+x")
	if !m.Closed() || !m.Saved {
		t.Fatalf("closed=%v saved=%v", m.Closed(), m.Saved)
	}
}

func TestExitUnmodifiedClosesWithoutSaving(t *testing.T) {
	m, saves := newTest("A=1\n")
	press(m, "ctrl+x")
	if !m.Closed() || m.Saved || len(*saves) != 0 {
		t.Fatal("expected a plain close")
	}
}

func TestExitModifiedAsks(t *testing.T) {
	m, saves := newTest("A=1\n")
	press(m, "#", "ctrl+x")
	if m.Closed() || m.state != askQuit {
		t.Fatal("expected the save prompt")
	}
	press(m, "n")
	if !m.Closed() || len(*saves) != 0 {
		t.Fatal("n should discard")
	}

	m, saves = newTest("A=1\n")
	press(m, "#", "ctrl+x", "y")
	if !m.Closed() || len(*saves) != 1 || (*saves)[0] != "#A=1\n" {
		t.Fatalf("y should save then close, saves=%q", *saves)
	}
}

func TestLintWarnsThenSavesOnSecondPress(t *testing.T) {
	m, saves := newTest("A=1\n")
	press(m, "o", "o", "p", "s", "enter", "ctrl+s")
	if len(*saves) != 0 || !strings.Contains(m.status, "isn't KEY=value") {
		t.Fatalf("expected a warning, got %q / %q", *saves, m.status)
	}
	press(m, "ctrl+s")
	if len(*saves) != 1 {
		t.Fatal("second ctrl+s should save anyway")
	}
}

func TestCutAndPasteLines(t *testing.T) {
	m, _ := newTest("A=1\nB=2\nC=3")
	press(m, "ctrl+k", "ctrl+k") // cut A and B together
	if m.Value() != "C=3" {
		t.Fatalf("after cut: %q", m.Value())
	}
	press(m, "down", "ctrl+u") // still on the only line; paste above it
	if m.Value() != "A=1\nB=2\nC=3" {
		t.Fatalf("after paste: %q", m.Value())
	}
}

func TestLint(t *testing.T) {
	for in, want := range map[string]string{
		"A=1\n# c\n\nB_2.x=\n": "",
		"export A=1":           "line 1: drop",
		"A=1\nnope":            "line 2 isn't",
		"1A=x":                 "line 1 isn't",
	} {
		if got := Lint(in); !strings.HasPrefix(got, want) || (want == "" && got != "") {
			t.Errorf("Lint(%q) = %q, want prefix %q", in, got, want)
		}
	}
}
