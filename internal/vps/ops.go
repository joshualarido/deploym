package vps

import (
	"bufio"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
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
	//go:embed scripts/apps.sh
	appsScript string
	//go:embed scripts/remove.sh
	removeScript string
	//go:embed scripts/stop.sh
	stopScript string
	//go:embed scripts/lib.sh
	libScript string
	//go:embed scripts/server_stats.sh
	serverStatsScript string
)

// Proxy modes (see scripts/lib.sh).
const (
	ProxyScarlet = "scarlet" // Caddy container installed by scarlet
	ProxySystem  = "system"  // the server's own Caddy service
	ProxyNone    = "none"    // no reverse proxy, host ports only
)

// ErrImageMissing means the registry has no image for the requested commit.
var ErrImageMissing = errors.New("image not found in registry")

// BusyError means someone else is deploying the same app/env.
type BusyError struct{ Msg string }

func (e *BusyError) Error() string { return e.Msg }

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

type SetupOpts struct {
	Proxy     string // ProxyScarlet, ProxySystem or ProxyNone
	Caddyfile string // for ProxySystem
	Email     string // Let's Encrypt contact, for ProxyScarlet
}

// Setup bootstraps the server interactively (may prompt for sudo).
func Setup(s config.Server, o SetupOpts) error {
	if o.Caddyfile == "" {
		o.Caddyfile = "/etc/caddy/Caddyfile"
	}
	return Interactive(s, buildScript(map[string]string{
		"ACME_EMAIL": o.Email, "PROXY_MODE": o.Proxy, "CADDYFILE": o.Caddyfile,
	}, setupScript))
}

// RegistryLogin stores GHCR pull credentials on the server.
func RegistryLogin(ctx context.Context, s config.Server, ghUser, token string) error {
	script := buildScript(map[string]string{"GH_USER": ghUser, "TOKEN": token},
		`printf '%s' "$TOKEN" | docker login ghcr.io -u "$GH_USER" --password-stdin >/dev/null`+"\n")
	_, err := Run(ctx, s, script)
	return err
}

// ---- apps ----

func appDir(app string) string { return Root + "/apps/" + app }

// SaveApp writes app.yaml to the app's server.
func SaveApp(ctx context.Context, app *config.App) error {
	b, err := app.Marshal()
	if err != nil {
		return err
	}
	return Upload(ctx, app.Server, appDir(app.Name)+"/app.yaml", b, 0o644)
}

// RemoveApp deletes everything scarlet has for app on its server.
func RemoveApp(ctx context.Context, app *config.App, w io.Writer) error {
	return Stream(ctx, app.Server, buildScript(map[string]string{"APP": app.Name, "IMAGE": app.Image}, libScript+removeScript), w)
}

// DiskStats is usage for one mounted filesystem.
type DiskStats struct {
	Mount string
	Used  uint64
	Total uint64
	Avail uint64
}

// Pct returns filesystem usage percentage (matching df's Used/(Used+Avail)
// so root-reserved blocks are reflected accurately).
func (d DiskStats) Pct() float64 {
	if denom := d.Used + d.Avail; denom > 0 {
		return float64(d.Used) * 100 / float64(denom)
	}
	if d.Total > 0 {
		return float64(d.Used) * 100 / float64(d.Total)
	}
	return 0
}

// DockerDiskEntry is one row from `docker system df`.
type DockerDiskEntry struct {
	Type        string
	TotalCount  string
	Active      string
	Size        string
	Reclaimable string
}

// HostStats is CPU, memory and storage health for a server.
type HostStats struct {
	CPUCores  int
	CPUPct    float64
	HasCPUPct bool
	Load1     float64
	Load5     float64
	Load15    float64
	UptimeSec int64
	Arch      string
	Hostname  string
	OS        string
	Kernel    string

	MemUsed   uint64
	MemTotal  uint64
	SwapUsed  uint64
	SwapTotal uint64

	Disk       DiskStats
	ExtraDisks []DiskStats
	DockerDisk []DockerDiskEntry
}

// HasHost reports whether any host resource metrics were collected.
func (h HostStats) HasHost() bool {
	return h.MemTotal > 0 || h.Disk.Total > 0 || h.CPUCores > 0
}

// MemPct returns memory usage percentage (0-100).
func (h HostStats) MemPct() float64 {
	if h.MemTotal == 0 {
		return 0
	}
	return float64(h.MemUsed) * 100 / float64(h.MemTotal)
}

// SwapPct returns swap usage percentage (0-100).
func (h HostStats) SwapPct() float64 {
	if h.SwapTotal == 0 {
		return 0
	}
	return float64(h.SwapUsed) * 100 / float64(h.SwapTotal)
}

// Overview is everything on one server: app configs, containers and host stats.
type Overview struct {
	Apps       []*config.App
	Containers []Container
	Others     []Other
	Host       HostStats
	NotSetUp   bool
	Proxy      string // proxy mode, empty if not configured yet
	BadConfigs []string
}

// Deployed returns env -> container for one app.
func (o *Overview) Deployed(app string) map[string]Container {
	return byEnv(o.Containers, app)
}

func (o *Overview) App(name string) *config.App {
	for _, a := range o.Apps {
		if a.Name == name {
			return a
		}
	}
	return nil
}

type OverviewOpts struct {
	Stats bool
	All   bool // include non-scarlet containers
}

// LoadOverview fetches app configs, containers and host stats in a single ssh round trip.
func LoadOverview(ctx context.Context, name string, s config.Server, o OverviewOpts) (*Overview, error) {
	vars := map[string]string{"APP": "", "STATS": b01(o.Stats), "ALL": b01(o.All)}
	out, err := Run(ctx, s, buildScript(vars, appsScript+"\n"+statusScript))
	if err != nil {
		return nil, err
	}
	return parseOverview(name, s, out), nil
}

// LoadServerStats fetches full host stats, Docker storage breakdown and
// per-container CPU/memory usage for one server in a single ssh round trip.
func LoadServerStats(ctx context.Context, name string, s config.Server) (*Overview, error) {
	vars := map[string]string{"APP": "", "STATS": "1", "ALL": "1"}
	out, err := Run(ctx, s, buildScript(vars, appsScript+"\n"+statusScript+"\n"+serverStatsScript))
	if err != nil {
		return nil, err
	}
	return parseOverview(name, s, out), nil
}

func parseOverview(name string, s config.Server, out string) *Overview {
	ov := &Overview{}
	var rest strings.Builder
	var cur *strings.Builder
	for _, line := range strings.Split(out, "\n") {
		switch {
		case line == "@@NOSETUP":
			ov.NotSetUp = true
		case strings.HasPrefix(line, "@@PROXY ") && cur == nil:
			ov.Proxy = strings.TrimPrefix(line, "@@PROXY ")
		case line == "@@APP":
			cur = &strings.Builder{}
		case line == "@@END" && cur != nil:
			a, err := config.ParseApp([]byte(cur.String()))
			if err != nil {
				ov.BadConfigs = append(ov.BadConfigs, err.Error())
			} else {
				a.Server, a.ServerName = s, name
				ov.Apps = append(ov.Apps, a)
			}
			cur = nil
		case cur != nil:
			cur.WriteString(line + "\n")
		default:
			rest.WriteString(line + "\n")
		}
	}
	ov.Containers, ov.Others, ov.Host = parseStatus(rest.String())
	return ov
}

// ---- deploy ----

type DeployRequest struct {
	Env     string
	SHA     string
	Message string // commit subject, shown in status views
	Actor   string // who is deploying (GitHub login)
}

// Deploy rolls out image:sha to env, streaming progress to w.
func Deploy(ctx context.Context, app *config.App, d DeployRequest, w io.Writer) error {
	e, err := app.Env(d.Env)
	if err != nil {
		return err
	}
	vars := map[string]string{
		"APP":         app.Name,
		"ENV_NAME":    d.Env,
		"IMAGE":       app.Image,
		"SHA":         d.SHA,
		"PORT":        strconv.Itoa(app.Port),
		"DOMAIN":      e.Domain,
		"ROUTE_PATHS": strings.Join(e.RoutePaths(), "\n"),
		"STRIP_PATH":  b01(e.StripPath),
		"VOLUMES":     strings.Join(app.Volumes, "\n"),
		"RELEASE":     app.Release,
		"HOST_PORT":   "",
		"HEALTH":      app.Healthcheck,
		"ACTOR":       oneLine(d.Actor, 40),
		"MESSAGE":     oneLine(d.Message, 100),
	}
	if vars["ACTOR"] == "" {
		vars["ACTOR"] = "unknown"
	}
	if e.Domain == "" && e.HostPort != 0 {
		vars["HOST_PORT"] = strconv.Itoa(e.HostPort)
	}
	err = Stream(ctx, app.Server, buildScript(vars, libScript+deployScript), w)
	var ee *ExitError
	if errors.As(err, &ee) {
		switch ee.Code {
		case 3:
			return ErrImageMissing
		case 4:
			return &BusyError{Msg: ee.Stderr}
		}
	}
	return err
}

// ---- stop / start ----

// SetRunning stops (running=false) or starts app/env's container. A stopped
// container is kept, so starting it again needs no image pull or rebuild.
func SetRunning(ctx context.Context, app *config.App, env string, running bool, w io.Writer) error {
	if _, err := app.Env(env); err != nil {
		return err
	}
	action := "stop"
	if running {
		action = "start"
	}
	err := Stream(ctx, app.Server, buildScript(map[string]string{
		"APP": app.Name, "ENV_NAME": env, "ACTION": action,
	}, stopScript), w)
	var ee *ExitError
	if errors.As(err, &ee) && ee.Code == 4 {
		return &BusyError{Msg: ee.Stderr}
	}
	return err
}

// ---- status ----

// Container is one scarlet-managed container.
type Container struct {
	App, Env, SHA    string
	State, Status    string
	Domain, HostPort string
	DeployedAt       time.Time
	DeployedBy       string
	Message          string
	Name             string
	CPU, Mem         string
}

func (c Container) Running() bool { return c.State == "running" }

// Other is a non-scarlet container.
type Other struct {
	Name, Image, State, Status, Ports string
	CPU, Mem                          string
}

func parseStatus(out string) ([]Container, []Other, HostStats) {
	var cs []Container
	var others []Other
	var host HostStats
	type stat struct{ cpu, mem string }
	stats := map[string]stat{}
	seenMounts := map[string]bool{}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		f := strings.Split(sc.Text(), "\t")
		switch {
		case f[0] == "C" && len(f) >= 11:
			at, _ := time.Parse(time.RFC3339, f[8])
			c := Container{App: f[1], Env: f[2], SHA: f[3], State: f[4], Status: f[5],
				Domain: f[6], HostPort: f[7], DeployedAt: at, DeployedBy: f[9], Name: f[10]}
			if len(f) >= 12 {
				c.Message = f[11]
			}
			cs = append(cs, c)
		case f[0] == "S" && len(f) >= 4:
			stats[f[1]] = stat{f[2], f[3]}
		case f[0] == "O" && len(f) >= 7:
			if f[6] != "" { // scarlet-managed, already listed
				continue
			}
			others = append(others, Other{Name: f[1], Image: f[2], State: f[3], Status: f[4], Ports: f[5]})
		case f[0] == "H" && len(f) >= 3:
			switch f[1] {
			case "mem":
				if len(f) >= 4 {
					usedKB, _ := strconv.ParseUint(f[2], 10, 64)
					totKB, _ := strconv.ParseUint(f[3], 10, 64)
					host.MemUsed = usedKB * 1024
					host.MemTotal = totKB * 1024
				}
				if len(f) >= 6 {
					sUsedKB, _ := strconv.ParseUint(f[4], 10, 64)
					sTotKB, _ := strconv.ParseUint(f[5], 10, 64)
					host.SwapUsed = sUsedKB * 1024
					host.SwapTotal = sTotKB * 1024
				}
			case "disk":
				if len(f) >= 6 {
					usedKB, _ := strconv.ParseUint(f[2], 10, 64)
					totKB, _ := strconv.ParseUint(f[3], 10, 64)
					availKB, _ := strconv.ParseUint(f[4], 10, 64)
					mount := f[5]
					if seenMounts[mount] || totKB == 0 {
						continue
					}
					seenMounts[mount] = true
					d := DiskStats{Mount: mount, Used: usedKB * 1024, Total: totKB * 1024, Avail: availKB * 1024}
					if host.Disk.Total == 0 {
						host.Disk = d
					} else {
						host.ExtraDisks = append(host.ExtraDisks, d)
					}
				}
			case "cpu":
				if len(f) >= 6 {
					host.CPUCores, _ = strconv.Atoi(f[2])
					host.Load1, _ = strconv.ParseFloat(f[3], 64)
					host.Load5, _ = strconv.ParseFloat(f[4], 64)
					host.Load15, _ = strconv.ParseFloat(f[5], 64)
				}
				if len(f) >= 7 {
					host.UptimeSec, _ = strconv.ParseInt(f[6], 10, 64)
				}
				if len(f) >= 8 {
					host.Arch = f[7]
				}
			case "cpupct":
				if pct, err := strconv.ParseFloat(f[2], 64); err == nil {
					if pct < 0 {
						pct = 0
					} else if pct > 100 {
						pct = 100
					}
					host.CPUPct = pct
					host.HasCPUPct = true
				}
			case "sys":
				if len(f) >= 5 {
					host.Hostname = f[2]
					host.OS = f[3]
					host.Kernel = f[4]
				}
			}
		case f[0] == "D" && len(f) >= 6:
			host.DockerDisk = append(host.DockerDisk, DockerDiskEntry{
				Type:        f[1],
				TotalCount:  f[2],
				Active:      f[3],
				Size:        f[4],
				Reclaimable: f[5],
			})
		}
	}
	for i := range cs {
		cs[i].CPU, cs[i].Mem = stats[cs[i].Name].cpu, stats[cs[i].Name].mem
	}
	for i := range others {
		others[i].CPU, others[i].Mem = stats[others[i].Name].cpu, stats[others[i].Name].mem
	}
	return cs, others, host
}

func byEnv(cs []Container, app string) map[string]Container {
	m := map[string]Container{}
	for _, c := range cs {
		if c.App != app {
			continue
		}
		if prev, ok := m[c.Env]; !ok || (!prev.Running() && c.Running()) {
			m[c.Env] = c
		}
	}
	return m
}

// Current returns env -> running container for app.
func Current(ctx context.Context, app *config.App) (map[string]Container, error) {
	out, err := Run(ctx, app.Server, buildScript(map[string]string{"APP": app.Name, "STATS": "0", "ALL": "0"}, statusScript))
	if err != nil {
		return nil, err
	}
	cs, _, _ := parseStatus(out)
	return byEnv(cs, app.Name), nil
}

// HistoryEntry is one past deploy.
type HistoryEntry struct {
	At                  time.Time
	Env, SHA            string
	DeployedBy, Message string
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
		f := strings.Split(line, "\t")
		if len(f) < 3 {
			f = strings.Fields(line)
		}
		if len(f) < 3 || (env != "" && f[1] != env) {
			continue
		}
		at, _ := time.Parse(time.RFC3339, f[0])
		h := HistoryEntry{At: at, Env: f[1], SHA: f[2]}
		if len(f) > 3 {
			h.DeployedBy = f[3]
		}
		if len(f) > 4 {
			h.Message = f[4]
		}
		hs = append([]HistoryEntry{h}, hs...)
	}
	return hs, nil
}

// Logs prints (or follows) the container logs of app/env.
func Logs(app *config.App, env string, tail int, follow bool) error {
	script := buildScript(map[string]string{
		"APP": app.Name, "ENV_NAME": env, "TAIL": strconv.Itoa(tail), "FOLLOW": b01(follow),
	}, logsScript)
	if follow {
		return Interactive(app.Server, script)
	}
	return Stream(context.Background(), app.Server, script, os.Stdout)
}

// EnvFilePath is where an environment's variables live on the server.
func EnvFilePath(app, env string) string { return appDir(app) + "/" + env + ".env" }

func PushEnv(ctx context.Context, app *config.App, env string, content []byte) error {
	return Upload(ctx, app.Server, EnvFilePath(app.Name, env), content, 0o600)
}

func PullEnv(ctx context.Context, app *config.App, env string) (string, error) {
	return Run(ctx, app.Server, "cat "+Quote(EnvFilePath(app.Name, env))+" 2>/dev/null || true\n")
}

func b01(v bool) string {
	if v {
		return "1"
	}
	return "0"
}

// oneLine makes s safe for a Docker label / tab-separated log line.
func oneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > max {
		s = string(r[:max-1]) + "…"
	}
	return s
}

// LogsCommand returns an ssh command that follows app/env's logs on a TTY
// (the TUI hands the terminal to it until ctrl+c).
func LogsCommand(app *config.App, env string, tail int) *exec.Cmd {
	remote := fmt.Sprintf(`c=$(docker ps -q --filter label=scarlet.app=%s --filter label=scarlet.env=%s | head -1); `+
		`if [ -z "$c" ]; then echo "nothing running"; sleep 2; exit 1; fi; docker logs -f --tail %d "$c"`,
		Quote(app.Name), Quote(env), tail)
	return exec.Command("ssh", append(sshArgs(app.Server, true), remote)...)
}
