package initflow

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"scarlet/internal/config"
	"scarlet/internal/vps"
)

func TestNeedsSetup(t *testing.T) {
	cases := []struct {
		name  string
		facts vps.Facts
		want  bool
	}{
		// vps01 today: set up by the earlier version, system Caddy, no proxy chosen yet
		{"set up before proxy modes existed", vps.Facts{"setup": "ok", "docker": "ok", "system_caddy": "active", "ports_busy": "1"}, true},
		{"system caddy wired", vps.Facts{"setup": "ok", "docker": "ok", "proxy": "system", "system_caddy": "active", "caddy_import": "ok"}, false},
		{"import line removed by hand", vps.Facts{"setup": "ok", "docker": "ok", "proxy": "system", "system_caddy": "active"}, true},
		{"system caddy stopped", vps.Facts{"setup": "ok", "docker": "ok", "proxy": "system", "caddy_import": "ok"}, true},
		{"scarlet caddy running", vps.Facts{"setup": "ok", "docker": "ok", "proxy": "scarlet", "caddy": "ok"}, false},
		{"scarlet caddy gone", vps.Facts{"setup": "ok", "docker": "ok", "proxy": "scarlet"}, true},
		{"no proxy chosen deliberately", vps.Facts{"setup": "ok", "docker": "ok", "proxy": "none"}, false},
		{"fresh server", vps.Facts{"docker": "missing"}, true},
	}
	for _, c := range cases {
		if got := needsSetup(c.facts); got != c.want {
			t.Errorf("%s: needsSetup = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestUncommitted(t *testing.T) {
	root := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.email", "t@t"}, {"config", "user.name", "t"}} {
		if _, err := git(root, args...); err != nil {
			t.Fatal(err)
		}
	}
	df := filepath.Join(root, "Dockerfile")
	if uncommitted(root, "Dockerfile") {
		t.Fatal("missing file isn't 'uncommitted'")
	}
	os.WriteFile(df, []byte("FROM scratch\n"), 0o644)
	if !uncommitted(root, "Dockerfile") {
		t.Fatal("untracked Dockerfile should need committing (this is what broke the first build)")
	}
	git(root, "add", "Dockerfile")
	git(root, "commit", "-qm", "x")
	if uncommitted(root, "Dockerfile") {
		t.Fatal("committed Dockerfile should be fine")
	}
	os.WriteFile(df, []byte("FROM alpine\n"), 0o644)
	if !uncommitted(root, "Dockerfile") {
		t.Fatal("modified Dockerfile should need committing")
	}
}

func TestRouteClash(t *testing.T) {
	web := &config.App{Name: "web", Environments: map[string]config.Environment{config.Staging: {Domain: "s.x.com"}}}
	api := &config.App{Name: "api", Environments: map[string]config.Environment{config.Staging: {Domain: "s.x.com", Paths: []string{"/api", "/.well-known"}}}}
	if err := routeClash(api, []*config.App{web, api}); err != nil {
		t.Errorf("different paths on one domain should be fine: %v", err)
	}
	dup := &config.App{Name: "web2", Environments: map[string]config.Environment{config.Production: {Domain: "s.x.com"}}}
	if err := routeClash(dup, []*config.App{web, api}); err == nil || !strings.Contains(err.Error(), "web/staging") {
		t.Errorf("want a clash with web/staging, got %v", err)
	}
	wk := &config.App{Name: "auth", Environments: map[string]config.Environment{config.Staging: {Domain: "s.x.com", Path: "/.well-known"}}}
	if err := routeClash(wk, []*config.App{web, api}); err == nil || !strings.Contains(err.Error(), "api/staging") {
		t.Errorf("want a clash with api/staging on /.well-known, got %v", err)
	}
}
