package skill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestContentKeepsFrontmatterFirst(t *testing.T) {
	c := string(Content("v1.2.3"))
	if !strings.HasPrefix(c, "---\nname: scarlet\n") {
		t.Fatalf("frontmatter must stay at the top:\n%.200s", c)
	}
	_, body, ok := strings.Cut(c[3:], "\n---\n")
	if !ok || !strings.HasPrefix(body, "\n<!-- Installed by scarlet v1.2.3.") {
		t.Fatalf("stamp should follow the frontmatter:\n%.400s", c)
	}
}

func TestSkillMentionsEveryCheck(t *testing.T) {
	// Keep the table in SKILL.md in sync with the check IDs.
	for _, id := range []string{"dev-server", "state", "migrations", "build-env", "env-file", "build", "release", "boot", "port", "health", "host", "sigterm"} {
		if !strings.Contains(string(content), "| `"+id+"`") {
			t.Errorf("SKILL.md's table has no row for %q", id)
		}
	}
}

func TestInstallAndRefresh(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	if _, err := Refresh("v2"); err == nil {
		t.Fatal("refresh should do nothing when the skill was never installed")
	}
	g, _ := GlobalDir()
	p, err := Install(g, "v1")
	if err != nil {
		t.Fatal(err)
	}
	if !Installed(g) {
		t.Fatal("Installed = false after Install")
	}
	if _, err := Refresh("v2"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	if !strings.Contains(string(b), "scarlet v2") {
		t.Error("refresh didn't update the version")
	}

	// someone else's skill named scarlet is left alone
	other := filepath.Join(t.TempDir(), "skills")
	os.MkdirAll(filepath.Join(other, Name), 0o755)
	os.WriteFile(filepath.Join(other, Name, "SKILL.md"), []byte("mine"), 0o644)
	if Installed(other) {
		t.Error("a skill scarlet didn't write counts as installed")
	}
}
