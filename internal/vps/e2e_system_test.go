package vps

// End-to-end test of the "system Caddy" mode, shaped like a real VPS where
// Caddy runs as a systemd service with its own Caddyfile and existing sites.
//
// A container stands in for the server: Caddy runs as a plain process, a
// fake `systemctl` reports it as an active service, and it shares the Docker
// host's network so 127.0.0.1:<port> reaches published app ports.
//
// Opt-in: SCARLET_E2E=1 go test ./internal/vps -run E2ESystem -v

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"scarlet/internal/config"
)

// Modeled on a real Caddyfile: existing sites must survive untouched.
const existingCaddyfile = `test.e2e.localhost {
	reverse_proxy 127.0.0.1:3999
}

existing.e2e.localhost {
	respond "existing ok"
}

www.existing.e2e.localhost {
	redir https://existing.e2e.localhost{uri} permanent
}
`

const fakeSystemctl = `#!/bin/sh
case "$*" in
  "is-active --quiet caddy") exit 0 ;;
  "show caddy -p ExecStart --value") echo "{ path=/usr/bin/caddy ; argv[]=/usr/bin/caddy run --environ --config /etc/caddy/Caddyfile ; ignore_errors=no }" ;;
  *) exit 1 ;;
esac
`

func hostExec(t *testing.T, args ...string) string {
	t.Helper()
	return sh(t, "docker", append([]string{"exec", "scarlet-e2e-host"}, args...)...)
}

// fetch requests https://domain/ through the server's Caddy.
func fetch(domain string) string {
	out, _ := exec.Command("docker", "exec", "scarlet-e2e-host", "curl", "-sk", "-m", "5",
		"--resolve", domain+":443:127.0.0.1", "https://"+domain+"/").CombinedOutput()
	return strings.TrimSpace(string(out))
}

func TestE2ESystemCaddy(t *testing.T) {
	if os.Getenv("SCARLET_E2E") != "1" {
		t.Skip("set SCARLET_E2E=1 to run against local Docker")
	}
	cleanup()
	t.Cleanup(cleanup)

	// ---- fake VPS ----
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "Caddyfile"), []byte(existingCaddyfile), 0o644)
	os.WriteFile(filepath.Join(dir, "systemctl"), []byte(fakeSystemctl), 0o755)
	os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(`FROM caddy:2
RUN apk add --no-cache bash docker-cli curl iproute2 util-linux
COPY systemctl /usr/local/bin/systemctl
COPY Caddyfile /etc/caddy/Caddyfile
CMD ["caddy", "run", "--config", "/etc/caddy/Caddyfile"]
`), 0o644)
	sh(t, "docker", "build", "-q", "-t", "scarlet-e2e-host:local", dir)
	sh(t, "docker", "run", "-d", "--name", "scarlet-e2e-host", "--network", "host",
		"-v", "/var/run/docker.sock:/var/run/docker.sock", "scarlet-e2e-host:local")
	deadline := time.Now().Add(20 * time.Second)
	for fetch("existing.e2e.localhost") != "existing ok" {
		if time.Now().After(deadline) {
			t.Fatalf("server's Caddy never came up: %q", fetch("existing.e2e.localhost"))
		}
		time.Sleep(500 * time.Millisecond)
	}

	Root = "/opt/scarlet"
	run := func(ctx context.Context, _ config.Server, script string, stdout, stderr io.Writer) error {
		cmd := exec.CommandContext(ctx, "docker", "exec", "-i", "scarlet-e2e-host", "bash", "-s")
		cmd.Stdin = strings.NewReader(script)
		cmd.Stdout, cmd.Stderr = stdout, stderr
		return cmd.Run()
	}
	runScript = run
	interactive = func(s config.Server, script string) error {
		var buf bytes.Buffer
		err := run(context.Background(), s, script, &buf, &buf)
		t.Logf("setup:\n%s", buf.String())
		return err
	}
	ctx := context.Background()
	srv := config.Server{}

	// ---- registry + images ----
	sh(t, "docker", "run", "-d", "--name", "scarlet-e2e-registry", "-p", "5055:5000", "registry:2")
	time.Sleep(time.Second)
	imgDir := t.TempDir()
	buildImage(t, imgDir, "v1", `["sh","-c","httpd -f -p $PORT -h /www"]`)
	buildImage(t, imgDir, "v2", `["sh","-c","httpd -f -p $PORT -h /www"]`)

	// 1. detection
	f, err := Check(ctx, srv)
	if err != nil {
		t.Fatal(err)
	}
	if f["system_caddy"] != "active" || f["caddyfile"] != "/etc/caddy/Caddyfile" || f["proxy"] != "" || f["ports_busy"] != "1" {
		t.Fatalf("facts = %v", f)
	}

	// 2. setup appends exactly one import line and leaves existing sites alone
	for i := 0; i < 2; i++ { // twice: must be idempotent
		if err := Setup(srv, SetupOpts{Proxy: ProxySystem, Caddyfile: f["caddyfile"]}); err != nil {
			t.Fatalf("setup #%d: %v", i+1, err)
		}
	}
	cf := hostExec(t, "cat", "/etc/caddy/Caddyfile")
	if !strings.HasPrefix(cf, strings.TrimSpace(existingCaddyfile)) {
		t.Fatalf("existing Caddyfile content changed:\n%s", cf)
	}
	if n := strings.Count(cf, "import /opt/scarlet/caddy/sites/*.caddy"); n != 1 {
		t.Fatalf("import line appears %d times:\n%s", n, cf)
	}
	if hostExec(t, "cat", "/etc/caddy/Caddyfile.bak-scarlet") != strings.TrimSpace(existingCaddyfile) {
		t.Fatal("backup doesn't match the original Caddyfile")
	}
	if got := fetch("existing.e2e.localhost"); got != "existing ok" {
		t.Fatalf("existing site broke after setup: %q", got)
	}
	if f, _ = Check(ctx, srv); f["proxy"] != ProxySystem || !f.OK("caddy_import") {
		t.Fatalf("facts after setup = %v", f)
	}

	// 3. deploys route through the server's Caddy via 127.0.0.1:<port>
	app := &config.App{Name: "e2e", Repo: "acme/e2e", Image: reg, Port: 3000, Healthcheck: "/", Server: srv,
		Environments: map[string]config.Environment{config.Staging: {Domain: "staging.e2e.localhost"}}}
	if err := SaveApp(ctx, app); err != nil {
		t.Fatal(err)
	}
	deploy := func(tag string) (string, error) {
		var buf bytes.Buffer
		err := Deploy(ctx, app, DeployRequest{Env: config.Staging, SHA: sha(tag), Message: "release " + tag, Actor: "tester"}, &buf)
		t.Logf("deploy %s:\n%s", tag, buf.String())
		return buf.String(), err
	}
	for _, tag := range []string{"v1", "v2"} {
		if _, err := deploy(tag); err != nil {
			t.Fatalf("deploy %s: %v", tag, err)
		}
		if got := fetch("staging.e2e.localhost"); got != tag {
			t.Fatalf("staging served %q, want %s", got, tag)
		}
	}
	ids := running(t, config.Staging)
	if len(ids) != 1 {
		t.Fatalf("%d staging containers, want 1", len(ids))
	}
	if port := sh(t, "docker", "port", ids[0]); !strings.HasPrefix(port, "3000/tcp -> 127.0.0.1:2") {
		t.Fatalf("container should only listen on 127.0.0.1:2xxxx, got %q", port)
	}
	site := hostExec(t, "cat", "/opt/scarlet/caddy/sites/_staging.e2e.localhost.caddy")
	if !strings.Contains(site, "reverse_proxy 127.0.0.1:2") {
		t.Fatalf("site file = %q", site)
	}

	// 4. a broken route can't take Caddy (or any site) down
	hostExec(t, "sh", "-c", "echo 'this is { not valid' > /opt/scarlet/caddy/sites/junk.x.caddy")
	out, err := deploy("v1")
	if err == nil || !strings.Contains(out, "Caddy rejected") {
		t.Fatalf("deploy with a broken route should fail cleanly, err=%v", err)
	}
	if got := fetch("staging.e2e.localhost"); got != "v2" {
		t.Fatalf("after failed reload staging served %q, want v2", got)
	}
	if got := fetch("existing.e2e.localhost"); got != "existing ok" {
		t.Fatalf("existing site broke after failed reload: %q", got)
	}
	if !strings.Contains(hostExec(t, "cat", "/opt/scarlet/caddy/sites/_staging.e2e.localhost.caddy"), strings.TrimPrefix(site, "")) {
		t.Fatal("site file wasn't restored after the failed reload")
	}
	if n := len(running(t, config.Staging)); n != 1 {
		t.Fatalf("%d staging containers after failed deploy, want 1", n)
	}
	hostExec(t, "rm", "/opt/scarlet/caddy/sites/junk.x.caddy")

	// 5. overview reports the proxy mode
	ov, err := LoadOverview(ctx, "vps", srv, OverviewOpts{})
	if err != nil || ov.Proxy != ProxySystem || len(ov.Apps) != 1 {
		t.Fatalf("overview = %+v, %v", ov, err)
	}

	// 6. removing the app removes its route and leaves the rest serving
	var buf bytes.Buffer
	if err := RemoveApp(ctx, app, &buf); err != nil {
		t.Fatalf("remove: %v\n%s", err, buf.String())
	}
	if got := fetch("staging.e2e.localhost"); got == "v2" {
		t.Fatal("staging still served after remove")
	}
	if got := fetch("existing.e2e.localhost"); got != "existing ok" {
		t.Fatalf("existing site broke after remove: %q", got)
	}
}
