package vps

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"scarlet/internal/config"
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

func TestRouteOwnerMultiPath(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "caddy", "routes", "api.staging.route"),
		"x.com\t/api\t0\tapi:3000\nx.com\t/.well-known\t0\tapi:3000\n")
	if got := strings.TrimSpace(runLib(t, root, `route_owner x.com /api other.staging`+"\n")); got != "api.staging" {
		t.Errorf("owner(/api) = %q, want api.staging", got)
	}
	if got := strings.TrimSpace(runLib(t, root, `route_owner x.com /.well-known other.staging`+"\n")); got != "api.staging" {
		t.Errorf("owner(/.well-known) = %q, want api.staging", got)
	}
	if got := strings.TrimSpace(runLib(t, root, `route_owner x.com /.well-known api.staging`+"\n")); got != "" {
		t.Errorf("own multi-path route reported as conflict: %q", got)
	}
	if got := strings.TrimSpace(runLib(t, root, `route_owner x.com / web.staging`+"\n")); got != "" {
		t.Errorf("root path should not conflict with /api + /.well-known: %q", got)
	}
}

func TestRoutesSyncMultiPath(t *testing.T) {
	root := t.TempDir()
	routes := filepath.Join(root, "caddy", "routes")
	write(t, filepath.Join(routes, "web.staging.route"), "app.x.com\t/\t0\tweb-1:8080\n")
	write(t, filepath.Join(routes, "api.staging.route"),
		"app.x.com\t/api\t0\tapi-1:3000\napp.x.com\t/.well-known\t0\tapi-1:3000\napp.x.com\t/api\t0\tapi-1:3000\n")
	runLib(t, root, "routes_sync\n")

	got := read(t, filepath.Join(root, "caddy", "sites", "_app.x.com.caddy"))
	want := `# Managed by scarlet: generated from caddy/routes, edits are overwritten.
app.x.com {
	@r1 path /.well-known /.well-known/*
	handle @r1 {
		reverse_proxy api-1:3000
	}
	@r2 path /api /api/*
	handle @r2 {
		reverse_proxy api-1:3000
	}
	handle {
		reverse_proxy web-1:8080
	}
}
`
	if got != want {
		t.Errorf("multi-path site:\n%s\nwant:\n%s", got, want)
	}
}

func TestDeployAndRemoveMultiPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("server scripts run on Linux")
	}
	root := t.TempDir()
	bin := t.TempDir()

	// Minimal stub for docker and sleep so deploy.sh/remove.sh can run end-to-end
	// without a real Docker daemon.
	dockerStub := `#!/usr/bin/env bash
case "$1" in
  pull|run|stop|rm|rmi|volume) exit 0 ;;
  inspect) echo "true 0"; exit 0 ;;
  ps)
    if [[ "$*" == *"{{.Names}}"* ]]; then echo "scarlet-caddy"; fi
    exit 0 ;;
  exec) exit 0 ;;
  images) exit 0 ;;
esac
exit 0
`
	sleepStub := "#!/usr/bin/env bash\nexit 0\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(dockerStub), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "sleep"), []byte(sleepStub), 0o755); err != nil {
		t.Fatal(err)
	}

	oldRoot, oldRun := Root, runScript
	Root = root
	runScript = func(ctx context.Context, _ config.Server, script string, stdout, stderr io.Writer) error {
		cmd := exec.CommandContext(ctx, "bash", "-s")
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
		cmd.Stdin = strings.NewReader(script)
		cmd.Stdout, cmd.Stderr = stdout, stderr
		err := cmd.Run()
		if ee, ok := err.(*exec.ExitError); ok {
			return &ExitError{Code: ee.ExitCode(), Stderr: ""}
		}
		return err
	}
	defer func() {
		Root = oldRoot
		runScript = oldRun
	}()

	ctx := context.Background()
	web := &config.App{
		Name: "web", Repo: "acme/web", Image: "ghcr.io/acme/web", Port: 8080,
		Environments: map[string]config.Environment{
			config.Staging: {Domain: "app.x.com"},
		},
	}
	api := &config.App{
		Name: "api", Repo: "acme/api", Image: "ghcr.io/acme/api", Port: 3000,
		Environments: map[string]config.Environment{
			config.Staging: {Domain: "app.x.com", Paths: []string{"/api", "/.well-known"}},
		},
	}

	var buf bytes.Buffer
	if err := Deploy(ctx, web, DeployRequest{Env: config.Staging, SHA: "1111111111111111111111111111111111111111", Actor: "tester"}, &buf); err != nil {
		t.Fatalf("deploy web: %v\n%s", err, buf.String())
	}
	buf.Reset()
	if err := Deploy(ctx, api, DeployRequest{Env: config.Staging, SHA: "2222222222222222222222222222222222222222", Actor: "tester"}, &buf); err != nil {
		t.Fatalf("deploy api: %v\n%s", err, buf.String())
	}

	// Verify multi-line route file was written.
	routeFile := read(t, filepath.Join(root, "caddy", "routes", "api.staging.route"))
	lines := strings.Split(strings.TrimSpace(routeFile), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "app.x.com\t/api\t0\t") || !strings.HasPrefix(lines[1], "app.x.com\t/.well-known\t0\t") {
		t.Fatalf("unexpected api.staging.route:\n%s", routeFile)
	}

	// Verify generated Caddyfile has /.well-known first, /api second, and web fallback last.
	site := read(t, filepath.Join(root, "caddy", "sites", "_app.x.com.caddy"))
	idxWK := strings.Index(site, "@r1 path /.well-known /.well-known/*")
	idxAPI := strings.Index(site, "@r2 path /api /api/*")
	idxRoot := strings.Index(site, "\thandle {\n\t\treverse_proxy scarlet-web-staging-")
	if idxWK < 0 || idxAPI < 0 || idxRoot < 0 || !(idxWK < idxAPI && idxAPI < idxRoot) {
		t.Fatalf("unexpected Caddyfile:\n%s", site)
	}

	// Verify conflict detection rejects another app claiming /.well-known.
	clash := &config.App{
		Name: "oauth", Repo: "acme/oauth", Image: "ghcr.io/acme/oauth", Port: 4000,
		Environments: map[string]config.Environment{
			config.Staging: {Domain: "app.x.com", Paths: []string{"/other", "/.well-known"}},
		},
	}
	buf.Reset()
	if err := Deploy(ctx, clash, DeployRequest{Env: config.Staging, SHA: "3333333333333333333333333333333333333333", Actor: "tester"}, &buf); err == nil {
		t.Fatalf("expected conflict error when claiming /.well-known; output:\n%s", buf.String())
	} else if !strings.Contains(buf.String(), "already routed to api/staging") {
		t.Fatalf("expected conflict message mentioning api/staging, got:\n%s", buf.String())
	}

	// Verify removing api cleans up all of its routes while keeping web on /.
	buf.Reset()
	if err := RemoveApp(ctx, api, &buf); err != nil {
		t.Fatalf("remove api: %v\n%s", err, buf.String())
	}
	if _, err := os.Stat(filepath.Join(root, "caddy", "routes", "api.staging.route")); !os.IsNotExist(err) {
		t.Fatalf("api.staging.route should be removed")
	}
	siteAfter := read(t, filepath.Join(root, "caddy", "sites", "_app.x.com.caddy"))
	if strings.Contains(siteAfter, "/.well-known") || strings.Contains(siteAfter, "/api") || !strings.Contains(siteAfter, "scarlet-web-staging-") {
		t.Fatalf("unexpected Caddyfile after remove:\n%s", siteAfter)
	}
}
