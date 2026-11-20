package initflow

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDetectEnvFile(t *testing.T) {
	touch := func(dir, name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("A=1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name  string
		files []string
		env   string
		want  string
	}{
		{"none", nil, "staging", ""},
		{"env-dot-file", []string{"staging.env"}, "staging", "staging.env"},
		{"dotenv-suffix", []string{".env.production"}, "production", ".env.production"},
		{"prefers env-dot-file", []string{".env.staging", "staging.env"}, "staging", "staging.env"},
		{"ignores bare .env", []string{".env"}, "production", ""},
		{"ignores other env", []string{"staging.env"}, "production", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, f := range c.files {
				touch(dir, f)
			}
			if got := detectEnvFile(dir, c.env); got != c.want {
				t.Errorf("detectEnvFile(%q) = %q, want %q", c.env, got, c.want)
			}
		})
	}

	t.Run("ignores directories", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "staging.env"), 0o755); err != nil {
			t.Fatal(err)
		}
		if got := detectEnvFile(dir, "staging"); got != "" {
			t.Errorf("got %q, want empty", got)
		}
	})
}
