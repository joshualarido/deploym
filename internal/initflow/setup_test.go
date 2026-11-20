package initflow

import (
	"testing"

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
