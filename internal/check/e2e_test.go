package check

// Runs the checks against tiny images on the local Docker daemon.
// Opt-in: SCARLET_E2E=1 go test ./internal/check -run E2E -v

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func fixture(t *testing.T, dockerfile string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestE2ECheck(t *testing.T) {
	if os.Getenv("SCARLET_E2E") != "1" {
		t.Skip("set SCARLET_E2E=1 to run against local Docker")
	}
	const base = "FROM busybox:1.36\nRUN mkdir -p /www /data && echo ok > /www/health\n"
	// busybox httpd ignores SIGTERM as PID 1, so a shell that traps it stands
	// in for a well-behaved server.
	serveDir := func(dir string) string {
		return base + `CMD ["sh", "-c", "trap 'exit 0' TERM; httpd -f -p $PORT -h ` + dir + ` & wait"]` + "\n"
	}
	serve := serveDir("/www")
	cases := []struct {
		name   string
		df     string
		opts   Options
		expect map[string]string
	}{
		{"good", serve,
			Options{Port: 3000, Health: "/health"},
			map[string]string{"build": Pass, "boot": Pass, "port": Pass, "health": Pass, "host": Pass, "sigterm": Pass}},
		{"ignores PORT", base + `CMD ["httpd", "-f", "-p", "5173", "-h", "/www"]` + "\n",
			Options{Port: 3000, Health: "/health", Timeout: 5 * time.Second},
			map[string]string{"boot": Pass, "port": Fail, "health": Skip}},
		{"localhost only", base + `CMD ["sh", "-c", "trap 'exit 0' TERM; httpd -f -p 127.0.0.1:$PORT -h /www & wait"]` + "\n",
			Options{Port: 3000, Health: "/health", Timeout: 5 * time.Second},
			map[string]string{"port": Fail}},
		{"crashes", base + `CMD ["sh", "-c", "echo missing SECRET; exit 1"]` + "\n",
			Options{Port: 3000, Health: "/health"},
			map[string]string{"boot": Fail, "port": Skip, "sigterm": Skip}},
		{"wrong health path", serve,
			Options{Port: 3000, Health: "/nope", Timeout: 4 * time.Second},
			map[string]string{"port": Pass, "health": Fail}},
		{"ignores SIGTERM", base + "CMD httpd -f -p $PORT -h /www\n",
			Options{Port: 3000, Health: "/health"},
			map[string]string{"health": Pass, "sigterm": Fail}},
		{"release writes to the volume", serveDir("/data"),
			Options{Port: 3000, Health: "/migrated", Release: "echo yes > /data/migrated", Volumes: []Volume{{Name: "data", Path: "/data"}}},
			map[string]string{"release": Pass, "health": Pass}},
		{"failing release", serve,
			Options{Port: 3000, Health: "/health", Release: "echo no migrations here; exit 1"},
			map[string]string{"release": Fail, "boot": Skip}},
		{"broken build", "FROM busybox:1.36\nRUN exit 3\n",
			Options{Port: 3000},
			map[string]string{"build": Fail, "boot": Skip}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			o := c.opts
			o.Context = fixture(t, c.df)
			r, err := Run(context.Background(), o)
			if err != nil {
				t.Fatal(err)
			}
			got := byID(r.Checks)
			for id, want := range c.expect {
				if got[id].Status != want {
					t.Errorf("%s = %s, want %s: %s", id, got[id].Status, want, got[id].Message)
				}
			}
		})
	}
}
