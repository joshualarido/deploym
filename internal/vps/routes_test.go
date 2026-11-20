package vps

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// runLib runs body after lib.sh with ROOT set to root.
func runLib(t *testing.T, root, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("server scripts run on Linux")
	}
	old := Root
	Root = root
	defer func() { Root = old }()
	cmd := exec.Command("bash", "-s")
	cmd.Stdin = strings.NewReader(buildScript(nil, libScript+"\n"+body))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
	return string(out)
}

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRoutesSyncSharedDomain(t *testing.T) {
	root := t.TempDir()
	routes := filepath.Join(root, "caddy", "routes")
	write(t, filepath.Join(routes, "web.staging.route"), "staging.x.com\t/\t0\tweb-1:8080\n")
	write(t, filepath.Join(routes, "api.staging.route"), "staging.x.com\t/api\t1\tapi-1:3000\n")
	write(t, filepath.Join(routes, "admin.staging.route"), "staging.x.com\t/api/admin\t0\tadmin-1:4000\n")
	write(t, filepath.Join(routes, "api.production.route"), "api.x.com\t/\t0\t127.0.0.1:20001\n")
	write(t, filepath.Join(routes, "api.production.route.bak"), "ignored.x.com\t/\t0\tnope\n")
	runLib(t, root, "routes_sync\n")

	got := read(t, filepath.Join(root, "caddy", "sites", "_staging.x.com.caddy"))
	want := `# Managed by scarlet: generated from caddy/routes, edits are overwritten.
staging.x.com {
	@r1 path /api/admin /api/admin/*
	handle @r1 {
		reverse_proxy admin-1:4000
	}
	@r2 path /api /api/*
	handle @r2 {
		uri strip_prefix /api
		reverse_proxy api-1:3000
	}
	handle {
		reverse_proxy web-1:8080
	}
}
`
	if got != want {
		t.Errorf("staging site:\n%s\nwant:\n%s", got, want)
	}
	if got := read(t, filepath.Join(root, "caddy", "sites", "_api.x.com.caddy")); !strings.Contains(got, "\thandle {\n\t\treverse_proxy 127.0.0.1:20001\n\t}\n}") {
		t.Errorf("api site:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(root, "caddy", "sites", "_ignored.x.com.caddy")); err == nil {
		t.Error("backup route files must be ignored")
	}
}

func TestRoutesSyncPathOnlyDomainGets404(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "caddy", "routes", "api.staging.route"), "x.com\t/api\t0\tapi:3000\n")
	runLib(t, root, "routes_sync\n")
	got := read(t, filepath.Join(root, "caddy", "sites", "_x.com.caddy"))
	if !strings.Contains(got, "\thandle {\n\t\trespond 404\n\t}\n}") {
		t.Errorf("want a 404 fallback:\n%s", got)
	}
}

func TestRoutesMigrateLegacySite(t *testing.T) {
	root := t.TempDir()
	sites := filepath.Join(root, "caddy", "sites")
	write(t, filepath.Join(sites, "web.production.caddy"), "# Managed by scarlet: web/production\nx.com {\n\treverse_proxy 127.0.0.1:20005\n}\n")
	write(t, filepath.Join(sites, "mine.caddy"), "other.com {\n\trespond hi\n}\n")
	runLib(t, root, "routes_sync\n")

	if got := read(t, filepath.Join(root, "caddy", "routes", "web.production.route")); got != "x.com\t/\t0\t127.0.0.1:20005\n" {
		t.Errorf("migrated route = %q", got)
	}
	if _, err := os.Stat(filepath.Join(sites, "web.production.caddy")); err == nil {
		t.Error("legacy site file should be removed")
	}
	if _, err := os.Stat(filepath.Join(sites, "mine.caddy")); err != nil {
		t.Error("files scarlet didn't write must be left alone")
	}
	if !strings.Contains(read(t, filepath.Join(sites, "_x.com.caddy")), "reverse_proxy 127.0.0.1:20005") {
		t.Error("site not regenerated from the migrated route")
	}
}

func TestRouteOwner(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "caddy", "routes", "web.staging.route"), "x.com\t/\t0\tweb:1\n")
	if got := strings.TrimSpace(runLib(t, root, `route_owner x.com / api.staging`+"\n")); got != "web.staging" {
		t.Errorf("owner = %q, want web.staging", got)
	}
	if got := strings.TrimSpace(runLib(t, root, `route_owner x.com / web.staging`+"\n")); got != "" {
		t.Errorf("own route reported as conflict: %q", got)
	}
	if got := strings.TrimSpace(runLib(t, root, `route_owner x.com /api api.staging`+"\n")); got != "" {
		t.Errorf("different path reported as conflict: %q", got)
	}
}
