package vps

// End-to-end test of the deploy script against the local Docker daemon.
// Opt-in: SCARLET_E2E=1 go test ./internal/vps -run E2E -v
// It creates (and removes) a `scarlet` network, a `scarlet-caddy` container
// without published ports, a registry on localhost:5055 and test images.

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"scarlet/internal/config"
)

const reg = "localhost:5055/scarlet-e2e"

func sh(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func quiet(name string, args ...string) { _ = exec.Command(name, args...).Run() }

func cleanup() {
	out, _ := exec.Command("docker", "ps", "-aq", "--filter", "label=scarlet.app=e2e").Output()
	for _, id := range strings.Fields(string(out)) {
		quiet("docker", "rm", "-f", id)
	}
	quiet("docker", "rm", "-f", "scarlet-caddy", "scarlet-e2e-registry", "scarlet-e2e-host")
	quiet("docker", "network", "rm", "scarlet")
	for _, tag := range []string{"v1", "v2", "bad"} {
		quiet("docker", "rmi", "-f", reg+":"+tag+strings.Repeat("0", 38))
	}
}

func buildImage(t *testing.T, dir, tag, cmd string) {
	t.Helper()
	df := "FROM busybox:1.36\nRUN mkdir /www && echo " + tag + " > /www/index.html\nCMD " + cmd + "\n"
	p := filepath.Join(dir, "Dockerfile."+tag)
	if err := os.WriteFile(p, []byte(df), 0o644); err != nil {
		t.Fatal(err)
	}
	img := reg + ":" + sha(tag)
	sh(t, "docker", "build", "-q", "-f", p, "-t", img, dir)
	sh(t, "docker", "push", "-q", img)
	quiet("docker", "rmi", img) // force deploy to actually pull
}

func sha(tag string) string { return tag + strings.Repeat("0", 40-len(tag)) }

func viaCaddy(t *testing.T, domain string) string {
	t.Helper()
	ip := sh(t, "docker", "inspect", "-f", "{{(index .NetworkSettings.Networks \"scarlet\").IPAddress}}", "scarlet-caddy")
	return sh(t, "docker", "run", "--rm", "--network", "scarlet", "curlimages/curl:8.11.1", "-sk",
		"--resolve", domain+":443:"+ip, "https://"+domain+"/")
}

func running(t *testing.T, env string) []string {
	out := sh(t, "docker", "ps", "-q", "--filter", "label=scarlet.app=e2e", "--filter", "label=scarlet.env="+env)
	return strings.Fields(out)
}

func TestE2EDeploy(t *testing.T) {
	if os.Getenv("SCARLET_E2E") != "1" {
		t.Skip("set SCARLET_E2E=1 to run against local Docker")
	}
	cleanup()
	t.Cleanup(cleanup)

	root := t.TempDir()
	Root = root
	runScript = func(ctx context.Context, _ config.Server, script string, stdout, stderr io.Writer) error {
		cmd := exec.CommandContext(ctx, "bash", "-s")
		cmd.Stdin = strings.NewReader(script)
		cmd.Stdout, cmd.Stderr = stdout, stderr
		return cmd.Run()
	}

	os.MkdirAll(filepath.Join(root, "caddy", "sites"), 0o755)
	os.WriteFile(filepath.Join(root, "caddy", "Caddyfile"), []byte("{\n\tlocal_certs\n}\nimport /etc/caddy/sites/*.caddy\n"), 0o644)
	sh(t, "docker", "network", "create", "scarlet")
	sh(t, "docker", "run", "-d", "--name", "scarlet-e2e-registry", "-p", "5055:5000", "registry:2")
	sh(t, "docker", "run", "-d", "--name", "scarlet-caddy", "--network", "scarlet",
		"-v", filepath.Join(root, "caddy")+":/etc/caddy", "caddy:2")

	sh(t, "docker", "pull", "-q", "curlimages/curl:8.11.1")
	imgDir := t.TempDir()
	time.Sleep(time.Second) // registry boot
	buildImage(t, imgDir, "v1", `["sh","-c","httpd -f -p $PORT -h /www"]`)
	buildImage(t, imgDir, "v2", `["sh","-c","httpd -f -p $PORT -h /www"]`)
	buildImage(t, imgDir, "bad", `["sh","-c","echo boom; exit 1"]`)

	app := &config.App{
		Name: "e2e", Repo: "acme/e2e", Image: reg, Port: 3000, Healthcheck: "/",
		Environments: map[string]config.Environment{
			config.Staging:    {Domain: "staging.e2e.localhost"},
			config.Production: {HostPort: 18080},
		},
	}
	ctx := context.Background()
	os.WriteFile(filepath.Join(root, ".version"), []byte("1\n"), 0o644)
	if err := SaveApp(ctx, app); err != nil {
		t.Fatalf("save app: %v", err)
	}
	if err := PushEnv(ctx, app, config.Staging, []byte("GREETING=hi 'there'\n")); err != nil {
		t.Fatalf("push env: %v", err)
	}
	if got, _ := PullEnv(ctx, app, config.Staging); got != "GREETING=hi 'there'\n" {
		t.Fatalf("env roundtrip = %q", got)
	}
	deploy := func(env, tag string) (string, error) {
		var buf bytes.Buffer
		err := Deploy(ctx, app, DeployRequest{Env: env, SHA: sha(tag), Message: "release " + tag, Actor: "tester"}, &buf)
		t.Logf("deploy %s %s:\n%s", env, tag, buf.String())
		return buf.String(), err
	}

	// 1. first deploy via Caddy
	if _, err := deploy(config.Staging, "v1"); err != nil {
		t.Fatalf("v1: %v", err)
	}
	if got := viaCaddy(t, "staging.e2e.localhost"); got != "v1" {
		t.Fatalf("caddy served %q, want v1", got)
	}

	// 2. zero-downtime upgrade: exactly one staging container afterwards
	if _, err := deploy(config.Staging, "v2"); err != nil {
		t.Fatalf("v2: %v", err)
	}
	if got := viaCaddy(t, "staging.e2e.localhost"); got != "v2" {
		t.Fatalf("caddy served %q, want v2", got)
	}
	if n := len(running(t, config.Staging)); n != 1 {
		t.Fatalf("%d staging containers, want 1", n)
	}

	// 3. a crashing build is rejected, v2 keeps serving
	out, err := deploy(config.Staging, "bad")
	if err == nil || !strings.Contains(out, "boom") {
		t.Fatalf("bad deploy should fail and show logs; err=%v", err)
	}
	if got := viaCaddy(t, "staging.e2e.localhost"); got != "v2" {
		t.Fatalf("after failed deploy caddy served %q, want v2", got)
	}

	// 4. unknown image
	if _, err := deploy(config.Staging, "nope"); !errors.Is(err, ErrImageMissing) {
		t.Fatalf("want ErrImageMissing, got %v", err)
	}

	// 5. host-port environment
	for _, tag := range []string{"v1", "v2"} {
		if _, err := deploy(config.Production, tag); err != nil {
			t.Fatalf("prod %s: %v", tag, err)
		}
		resp, err := http.Get("http://localhost:18080/")
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if strings.TrimSpace(string(body)) != tag {
			t.Fatalf("prod served %q, want %s", body, tag)
		}
	}
	// failed deploy on host port restores the old container
	if _, err := deploy(config.Production, "bad"); err == nil {
		t.Fatal("bad prod deploy should fail")
	}
	if resp, err := http.Get("http://localhost:18080/"); err != nil {
		t.Fatalf("prod down after failed deploy: %v", err)
	} else {
		resp.Body.Close()
	}

	// 6. redeploy same commit
	if _, err := deploy(config.Staging, "v2"); err != nil {
		t.Fatalf("redeploy: %v", err)
	}

	// 7. status + history
	cur, err := Current(ctx, app)
	if err != nil {
		t.Fatal(err)
	}
	if cur[config.Staging].SHA != sha("v2") || cur[config.Production].SHA != sha("v2") {
		t.Fatalf("current = %+v", cur)
	}
	if cur[config.Staging].Domain != "staging.e2e.localhost" || cur[config.Production].HostPort != "18080" {
		t.Fatalf("labels not parsed: %+v", cur)
	}
	hist, err := History(ctx, app, config.Staging)
	if err != nil {
		t.Fatal(err)
	}
	if len(hist) != 3 || hist[0].SHA != sha("v2") || hist[2].SHA != sha("v1") {
		t.Fatalf("staging history = %+v", hist)
	}
	if hist[0].Message != "release v2" || hist[0].DeployedBy != "tester" {
		t.Fatalf("history entry = %+v", hist[0])
	}

	// 8. overview: app.yaml + containers in one call
	ov, err := LoadOverview(ctx, "local", config.Server{}, OverviewOpts{Stats: true, All: true})
	if err != nil {
		t.Fatal(err)
	}
	if ov.NotSetUp || len(ov.Apps) != 1 || ov.Apps[0].Name != "e2e" || ov.Apps[0].ServerName != "local" {
		t.Fatalf("overview apps = %+v (notsetup=%v, bad=%v)", ov.Apps, ov.NotSetUp, ov.BadConfigs)
	}
	dep := ov.Deployed("e2e")
	if dep[config.Staging].Message != "release v2" || dep[config.Staging].Mem == "" {
		t.Fatalf("deployed staging = %+v", dep[config.Staging])
	}
	for _, o := range ov.Others {
		if strings.HasPrefix(o.Name, "scarlet-e2e-staging") {
			t.Fatalf("scarlet container listed as other: %+v", o)
		}
	}

	// 9. remove the app entirely
	var buf bytes.Buffer
	if err := RemoveApp(ctx, app, &buf); err != nil {
		t.Fatalf("remove: %v\n%s", err, buf.String())
	}
	if n := len(running(t, config.Staging)) + len(running(t, config.Production)); n != 0 {
		t.Fatalf("%d containers left after remove", n)
	}
	if _, err := os.Stat(filepath.Join(root, "apps", "e2e")); !os.IsNotExist(err) {
		t.Fatalf("app dir still exists")
	}
	if _, err := os.Stat(filepath.Join(root, "caddy", "sites", "e2e.staging.caddy")); !os.IsNotExist(err) {
		t.Fatalf("caddy site still exists")
	}
}
