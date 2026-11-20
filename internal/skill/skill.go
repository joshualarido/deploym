// Package skill ships the agent skill that teaches a coding agent scarlet's
// contract and how to use `scarlet check`. It's embedded in the binary so
// the skill always matches the scarlet version that runs the check.
package skill

import (
	"bytes"
	_ "embed"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

//go:embed SKILL.md
var content []byte

// Name is the skill's directory name.
const Name = "scarlet"

// Content returns SKILL.md stamped with the scarlet version.
func Content(version string) []byte {
	stamp := []byte("\n<!-- Installed by scarlet " + version + ". `scarlet skill install` updates it. -->\n")
	end := bytes.Index(content[3:], []byte("\n---\n"))
	if end < 0 {
		return append(append([]byte{}, content...), stamp...)
	}
	end += 3 + len("\n---\n")
	out := append([]byte{}, content[:end]...)
	out = append(out, stamp...)
	return append(out, content[end:]...)
}

// GlobalDir is the per-user skills directory (~/.claude/skills).
func GlobalDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".claude", "skills"), nil
}

// ProjectDir is the skills directory inside a repo.
func ProjectDir(root string) string { return filepath.Join(root, ".claude", "skills") }

// Install writes <dir>/scarlet/SKILL.md and returns its path.
func Install(dir, version string) (string, error) {
	p := filepath.Join(dir, Name, "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return "", err
	}
	return p, os.WriteFile(p, Content(version), 0o644)
}

// Installed reports whether dir holds a skill scarlet installed (so a
// refresh never overwrites someone else's "scarlet" skill).
func Installed(dir string) bool {
	b, err := os.ReadFile(filepath.Join(dir, Name, "SKILL.md"))
	return err == nil && strings.Contains(string(b), "<!-- Installed by scarlet ")
}

// Refresh rewrites the global skill if scarlet installed it before.
func Refresh(version string) (string, error) {
	dir, err := GlobalDir()
	if err != nil {
		return "", err
	}
	if !Installed(dir) {
		return "", errors.New("not installed")
	}
	return Install(dir, version)
}
