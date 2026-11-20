package vps

import (
	"bufio"
	"context"
	_ "embed"
	"errors"
	"io"
	"os"
	"os/user"
	"strconv"
	"strings"
	"time"

	"scarlet/internal/config"
)

var (
	//go:embed scripts/setup.sh
	setupScript string
	//go:embed scripts/check.sh
	checkScript string
	//go:embed scripts/deploy.sh
	deployScript string
	//go:embed scripts/status.sh
	statusScript string
	//go:embed scripts/logs.sh
	logsScript string
)

// ErrImageMissing means the registry has no image for the requested commit.
var ErrImageMissing = errors.New("image not found in registry")

// Facts describes a server's readiness.
type Facts map[string]string

func (f Facts) OK(key string) bool { return f[key] == "ok" }

func Check(ctx context.Context, s config.Server) (Facts, error) {
	out, err := Run(ctx, s, buildScript(nil, checkScript))
	if err != nil {
		return nil, err
	}
	f := Facts{}
	for _, line := range strings.Split(out, "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			f[k] = v
		}
	}
	return f, nil
}

// Setup bootstraps the server interactively (may prompt for sudo).
func Setup(s config.Server, acmeEmail string) error {
	return Interactive(s, buildScript(map[string]string{"ACME_EMAIL": acmeEmail}, setupScript))
}

// RegistryLogin stores GHCR pull credentials on the server.
func RegistryLogin(ctx context.Context, s config.Server, ghUser, token string) error {
	script := buildScript(map[string]string{"GH_USER": ghUser, "TOKEN": token},
		`printf '%s' "$TOKEN" | docker login ghcr.io -u "$GH_USER" --password-stdin >/dev/null`+"\n")
	_, err := Run(ctx, s, script)
	return err
}

// Deploy rolls out image:sha to env, streaming progress to w.
func Deploy(ctx context.Context, app *config.App, env, sha string, w io.Writer) error {
	e, err := app.Env(env)
	if err != nil {
		return err
	}
	vars := map[string]string{
		"APP":       app.Name,
		"ENV_NAME":  env,
		"IMAGE":     app.Image,
		"SHA":       sha,
		"PORT":      strconv.Itoa(app.Port),
		"DOMAIN":    e.Domain,
		"HOST_PORT": "",
		"HEALTH":    app.Healthcheck,
		"ACTOR":     actor(),
	}
	if e.Domain == "" && e.HostPort != 0 {
		vars["HOST_PORT"] = strconv.Itoa(e.HostPort)
	}
	err = Stream(ctx, app.Server, buildScript(vars, deployScript), w)
	var ee *ExitError
	if errors.As(err, &ee) && ee.Code == 3 {
		return ErrImageMissing
	}
	return err
}

// Container is one scarlet-managed container.
type Container struct {
	App, Env, SHA    string
	State, Status    string
	Domain, HostPort string
	DeployedAt       time.Time
	DeployedBy       string
	Name             string
	CPU, Mem         string
}

// Other is a non-scarlet container (shown with --all).
type Other struct {
	Name, Image, State, Status, Ports string
	CPU, Mem                          string
}

type StatusOpts struct {
	App   string // empty = every app on the server
	Stats bool
	All   bool
}

func Status(ctx context.Context, s config.Server, o StatusOpts) ([]Container, []Other, error) {
	b := func(v bool) string {
		if v {
			return "1"
		}
		return "0"
	}
	out, err := Run(ctx, s, buildScript(map[string]string{
		"APP": o.App, "STATS": b(o.Stats), "ALL": b(o.All),
	}, statusScript))
	if err != nil {
		return nil, nil, err
	}
	var cs []Container
	var others []Other
	type stat struct{ cpu, mem string }
	stats := map[string]stat{}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		f := strings.Split(sc.Text(), "\t")
		switch {
		case f[0] == "C" && len(f) >= 11:
			at, _ := time.Parse(time.RFC3339, f[8])
			cs = append(cs, Container{App: f[1], Env: f[2], SHA: f[3], State: f[4], Status: f[5],
				Domain: f[6], HostPort: f[7], DeployedAt: at, DeployedBy: f[9], Name: f[10]})
		case f[0] == "S" && len(f) >= 4:
			stats[f[1]] = stat{f[2], f[3]}
		case f[0] == "O" && len(f) >= 7:
			if f[6] != "" { // scarlet-managed, already listed
				continue
			}
			others = append(others, Other{Name: f[1], Image: f[2], State: f[3], Status: f[4], Ports: f[5]})
		}
	}
	for i := range cs {
		cs[i].CPU, cs[i].Mem = stats[cs[i].Name].cpu, stats[cs[i].Name].mem
	}
	for i := range others {
		others[i].CPU, others[i].Mem = stats[others[i].Name].cpu, stats[others[i].Name].mem
	}
	return cs, others, nil
}

// Current returns env -> running container for app.
func Current(ctx context.Context, app *config.App) (map[string]Container, error) {
	cs, _, err := Status(ctx, app.Server, StatusOpts{App: app.Name})
	if err != nil {
		return nil, err
	}
	m := map[string]Container{}
	for _, c := range cs {
		if prev, ok := m[c.Env]; !ok || (prev.State != "running" && c.State == "running") {
			m[c.Env] = c
		}
	}
	return m, nil
}

// HistoryEntry is one past deploy.
type HistoryEntry struct {
	At         time.Time
	Env, SHA   string
	DeployedBy string
}

// History returns deploys of app (newest first), optionally filtered by env.
func History(ctx context.Context, app *config.App, env string) ([]HistoryEntry, error) {
	out, err := Run(ctx, app.Server, buildScript(map[string]string{"APP": app.Name},
		`cat "$ROOT/apps/$APP/history.log" 2>/dev/null || true`+"\n"))
	if err != nil {
		return nil, err
	}
	var hs []HistoryEntry
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 || (env != "" && f[1] != env) {
			continue
		}
		at, _ := time.Parse(time.RFC3339, f[0])
		h := HistoryEntry{At: at, Env: f[1], SHA: f[2]}
		if len(f) > 3 {
			h.DeployedBy = f[3]
		}
		hs = append([]HistoryEntry{h}, hs...)
	}
	return hs, nil
}

// Logs prints (or follows) the container logs of app/env.
func Logs(app *config.App, env string, tail int, follow bool) error {
	f := "0"
	if follow {
		f = "1"
	}
	script := buildScript(map[string]string{
		"APP": app.Name, "ENV_NAME": env, "TAIL": strconv.Itoa(tail), "FOLLOW": f,
	}, logsScript)
	if follow {
		return Interactive(app.Server, script)
	}
	return Stream(context.Background(), app.Server, script, os.Stdout)
}

// EnvFilePath is where an environment's variables live on the server.
func EnvFilePath(app, env string) string {
	return Root + "/apps/" + app + "/" + env + ".env"
}

func PushEnv(ctx context.Context, app *config.App, env string, content []byte) error {
	return Upload(ctx, app.Server, EnvFilePath(app.Name, env), content, 0o600)
}

func PullEnv(ctx context.Context, app *config.App, env string) (string, error) {
	return Run(ctx, app.Server, "cat "+Quote(EnvFilePath(app.Name, env))+" 2>/dev/null || true\n")
}

func actor() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return strings.ReplaceAll(u.Username, " ", "_")
	}
	return "unknown"
}
