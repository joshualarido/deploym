// Package check verifies that a repo's image will work when scarlet deploys
// it: it builds the image, runs it the way the server does (PORT, env file,
// volumes, release command), and checks the health path, the Host header,
// and that it stops on SIGTERM. It also flags known traps from the files
// alone (dev servers, data outside volumes, unrun migrations).
//
// The result is deterministic and machine-readable, so both `scarlet init`
// and a coding agent can act on it.
package check

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"scarlet/internal/config"
)

type Volume = config.Volume

// Status of one check.
const (
	Pass = "pass"
	Fail = "fail"
	Warn = "warn"
	Skip = "skip"
)

type Result struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

func pass(id, msg string) Result       { return Result{id, Pass, msg, ""} }
func fail(id, msg, hint string) Result { return Result{id, Fail, msg, hint} }
func warn(id, msg, hint string) Result { return Result{id, Warn, msg, hint} }
func skip(id, msg string) Result       { return Result{id, Skip, msg, ""} }

type Report struct {
	OK     bool     `json:"ok"`
	Image  string   `json:"image,omitempty"`
	Port   int      `json:"port"`
	Health string   `json:"health"`
	Checks []Result `json:"checks"`
}

func (r *Report) add(rs ...Result) { r.Checks = append(r.Checks, rs...) }

type Options struct {
	Context    string // build context (absolute)
	Dockerfile string // path to the Dockerfile (absolute)
	EnvFile    string // optional
	Port       int    // the app's port; 0 = the Dockerfile's EXPOSE, else 3000
	Health     string // health path; "" accepts any HTTP response
	Volumes    []Volume
	Release    string
	Domain     string    // Host header the app must accept
	Log        io.Writer // build and release output; nil discards it
	Timeout    time.Duration
}

const defaultDomain = "app.scarlet-check.example"

// Run executes every check. It only returns an error when the checks
// themselves can't run (bad options); everything else is in the Report.
func Run(ctx context.Context, o Options) (*Report, error) {
	if o.Context == "" {
		return nil, errors.New("no build context")
	}
	if o.Dockerfile == "" {
		o.Dockerfile = filepath.Join(o.Context, "Dockerfile")
	}
	if o.Domain == "" {
		o.Domain = defaultDomain
	}
	if o.Timeout == 0 {
		o.Timeout = 60 * time.Second
	}
	if o.Log == nil {
		o.Log = io.Discard
	}
	df, err := parseDockerfile(o.Dockerfile)
	if err != nil {
		return nil, fmt.Errorf("reading Dockerfile: %w", err)
	}
	if o.Port == 0 {
		o.Port = 3000
		if len(df.Expose) > 0 {
			o.Port = df.Expose[0]
		}
	}
	env := map[string]string{}
	if o.EnvFile != "" {
		if env, err = readEnvFile(o.EnvFile); err != nil {
			return nil, fmt.Errorf("reading env file: %w", err)
		}
	}

	r := &Report{Port: o.Port, Health: o.Health}
	r.add(staticChecks(&o, df, env)...)
	runtimeChecks(ctx, &o, df, r)
	r.OK = true
	for _, c := range r.Checks {
		if c.Status == Fail {
			r.OK = false
		}
	}
	return r, nil
}

var runtimeIDs = []string{"build", "release", "boot", "port", "health", "host", "sigterm"}

// skipRest marks every runtime check from `from` on as skipped.
func skipRest(r *Report, o *Options, from, why string) {
	started := false
	for _, id := range runtimeIDs {
		started = started || id == from
		if started && (id != "release" || o.Release != "") {
			r.add(skip(id, why))
		}
	}
}

func runtimeChecks(ctx context.Context, o *Options, df *dockerfile, r *Report) {
	if _, err := exec.LookPath("docker"); err != nil {
		r.add(fail("build", "Docker isn't installed, so the image couldn't be built or run.", "Install Docker Desktop (or Docker Engine) and run the check again."))
		skipRest(r, o, "release", "needs Docker")
		return
	}
	if err := exec.CommandContext(ctx, "docker", "info").Run(); err != nil {
		r.add(fail("build", "Docker isn't running, so the image couldn't be built or run.", "Start Docker and run the check again."))
		skipRest(r, o, "release", "needs Docker")
		return
	}

	// build
	r.Image = "scarlet-check/" + imageName(o.Context) + ":latest"
	tail := &tailBuffer{max: 25}
	build := exec.CommandContext(ctx, "docker", "build", "-f", o.Dockerfile, "-t", r.Image, o.Context)
	build.Stdout, build.Stderr = io.MultiWriter(o.Log, tail), io.MultiWriter(o.Log, tail)
	if err := build.Run(); err != nil {
		r.add(fail("build", "docker build failed:\n"+tail.String(), "Fix the Dockerfile. Check .dockerignore didn't exclude a file the build needs."))
		skipRest(r, o, "release", "the image didn't build")
		return
	}
	r.add(pass("build", "Image builds"))

	id := strconv.FormatInt(time.Now().UnixNano()%1e9, 36)
	name := "scarlet-check-" + id
	var volArgs []string
	var volNames []string
	for _, v := range o.Volumes {
		vn := name + "-" + v.Name
		volNames = append(volNames, vn)
		volArgs = append(volArgs, "-v", vn+":"+v.Path)
	}
	defer func() {
		_ = exec.Command("docker", "rm", "-f", name).Run()
		for _, vn := range volNames {
			_ = exec.Command("docker", "volume", "rm", "-f", vn).Run()
		}
	}()
	base := []string{"-e", "PORT=" + strconv.Itoa(o.Port)}
	if o.EnvFile != "" {
		base = append(base, "--env-file", o.EnvFile)
	}
	base = append(base, volArgs...)

	// release
	if o.Release != "" {
		rctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		args := append([]string{"run", "--rm", "--name", name + "-release"}, base...)
		args = append(args, "--entrypoint", "/bin/sh", r.Image, "-c", o.Release)
		rel := exec.CommandContext(rctx, "docker", args...)
		rtail := &tailBuffer{max: 25}
		rel.Stdout, rel.Stderr = io.MultiWriter(o.Log, rtail), io.MultiWriter(o.Log, rtail)
		err := rel.Run()
		cancel()
		if err != nil {
			r.add(fail("release", "The release command `"+o.Release+"` failed:\n"+rtail.String(),
				"The release runs in a one-off container of this image with /bin/sh, the env file and the volumes. Make sure the tool it calls and its files (e.g. migrations) are in the runtime image."))
			skipRest(r, o, "boot", "the release command failed")
			return
		}
		r.add(pass("release", "Release command succeeded: "+o.Release))
	}

	// start
	args := append([]string{"run", "-d", "--name", name, "-p", "127.0.0.1::" + strconv.Itoa(o.Port)}, base...)
	args = append(args, r.Image)
	if out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput(); err != nil {
		r.add(fail("boot", "docker run failed: "+strings.TrimSpace(string(out)), ""))
		skipRest(r, o, "port", "the container didn't start")
		return
	}
	hostPort, err := publishedPort(ctx, name, o.Port)
	if err != nil {
		r.add(fail("boot", err.Error(), ""))
		skipRest(r, o, "port", "the container didn't start")
		return
	}
	baseURL := "http://127.0.0.1:" + hostPort
	healthPath := o.Health
	if healthPath == "" {
		healthPath = "/"
	}

	// wait for health
	client := &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	deadline := time.Now().Add(o.Timeout)
	lastStatus := 0
	healthy := false
	for time.Now().Before(deadline) {
		if running, code := containerState(ctx, name); !running {
			r.add(fail("boot", fmt.Sprintf("The container exited during startup (exit code %d). Last logs:\n%s", code, logs(name, 25)),
				"Usually a missing or invalid env var, or a file the runtime image doesn't contain."))
			skipRest(r, o, "port", "the container exited")
			return
		}
		if st, err := get(client, baseURL+healthPath, ""); err == nil {
			lastStatus = st
			if o.Health == "" || st < 400 {
				healthy = true
				break
			}
		}
		time.Sleep(time.Second)
	}
	r.add(pass("boot", "The container starts and stays up"))

	if !healthy {
		listens := listeningPorts(ctx, name)
		var other []string
		local := false
		onPort := false
		for _, l := range listens {
			if l.port == o.Port {
				onPort = true
				local = local || l.loopback
			} else {
				other = append(other, strconv.Itoa(l.port))
			}
		}
		switch {
		case onPort && local && !anyPublic(listens, o.Port):
			r.add(fail("port", fmt.Sprintf("The app listens on port %d, but only on localhost inside the container, so nothing outside can reach it.", o.Port),
				"Bind to 0.0.0.0 (e.g. `--host 0.0.0.0`, or listen without a host)."))
			r.add(skip("health", "the port isn't reachable"))
		case !onPort && len(other) > 0:
			r.add(fail("port", fmt.Sprintf("Nothing listens on PORT=%d; the app listens on %s instead.", o.Port, strings.Join(other, ", ")),
				fmt.Sprintf("Read the port from the PORT environment variable, or set the app's port to %s in scarlet.", other[0])))
			r.add(skip("health", "the port isn't reachable"))
		case !onPort:
			r.add(fail("port", fmt.Sprintf("Nothing listened on PORT=%d within %s. Last logs:\n%s", o.Port, o.Timeout, logs(name, 15)),
				"Make the server listen on the PORT environment variable."))
			r.add(skip("health", "the port isn't reachable"))
		default:
			r.add(pass("port", fmt.Sprintf("Listens on PORT=%d", o.Port)))
			msg := fmt.Sprintf("GET %s never returned 2xx/3xx within %s", healthPath, o.Timeout)
			if lastStatus != 0 {
				msg += fmt.Sprintf(" (last: %d)", lastStatus)
			}
			r.add(fail("health", msg+".", "Add a cheap route that returns 200 once the app is ready, and use it as the health path."))
		}
		r.add(skip("host", "needs a healthy app"))
	} else {
		r.add(pass("port", fmt.Sprintf("Listens on PORT=%d", o.Port)))
		if o.Health == "" {
			r.add(warn("health", "No health path set, so deploys only check that the container stays up.", "Set a health path (e.g. /health) so traffic only switches once the app answers."))
		} else {
			r.add(pass("health", fmt.Sprintf("GET %s returned %d", healthPath, lastStatus)))
		}

		// host
		st, body, err := getBody(client, baseURL+healthPath, o.Domain)
		switch {
		case err != nil:
			r.add(fail("host", "Request with Host: "+o.Domain+" failed: "+err.Error(), ""))
		case st >= 400 && (o.Health != "" || st != lastStatus):
			hint := "Accept any Host header; Caddy in front only forwards your domains."
			if strings.Contains(body, "allowedHosts") || strings.Contains(body, "not allowed") {
				hint = "Vite's host check rejects unknown hosts. This usually means the dev server is running; a production build served by a static server has no host check. Otherwise set server.allowedHosts / preview.allowedHosts."
			}
			r.add(fail("host", fmt.Sprintf("With Host: %s the app answered %d, so it would reject requests for its real domain.", o.Domain, st), hint))
		default:
			r.add(pass("host", "Accepts requests for its domain"))
		}
	}

	// sigterm
	start := time.Now()
	_ = exec.CommandContext(ctx, "docker", "stop", "-t", "15", name).Run()
	took := time.Since(start)
	switch {
	case took > 10*time.Second:
		hint := "Run the server as PID 1 with an exec-form CMD, e.g. CMD [\"node\", \"dist/index.js\"], and close it on SIGTERM."
		if df.CmdShell {
			hint = "The CMD uses shell form, so /bin/sh is PID 1 and doesn't pass SIGTERM on. Use exec form, e.g. CMD [\"node\", \"dist/index.js\"]."
		}
		r.add(fail("sigterm", fmt.Sprintf("The container took %.0fs to stop; scarlet kills it after 10s, cutting off requests in flight.", took.Seconds()), hint))
	default:
		r.add(pass("sigterm", fmt.Sprintf("Stops on SIGTERM in %.1fs", took.Seconds())))
	}
}

func anyPublic(ls []listen, port int) bool {
	for _, l := range ls {
		if l.port == port && !l.loopback {
			return true
		}
	}
	return false
}

func get(c *http.Client, url, host string) (int, error) {
	st, _, err := getBody(c, url, host)
	return st, err
}

func getBody(c *http.Client, url, host string) (int, string, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return 0, "", err
	}
	if host != "" {
		req.Host = host
	}
	resp, err := c.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	return resp.StatusCode, string(b), nil
}

func publishedPort(ctx context.Context, name string, port int) (string, error) {
	out, err := exec.CommandContext(ctx, "docker", "port", name, strconv.Itoa(port)+"/tcp").Output()
	if err != nil {
		return "", errors.New("couldn't find the container's published port")
	}
	line := strings.TrimSpace(strings.Split(string(out), "\n")[0])
	if i := strings.LastIndex(line, ":"); i >= 0 {
		return line[i+1:], nil
	}
	return "", fmt.Errorf("unexpected `docker port` output %q", line)
}

func containerState(ctx context.Context, name string) (bool, int) {
	out, err := exec.CommandContext(ctx, "docker", "inspect", "-f", "{{.State.Running}} {{.State.ExitCode}}", name).Output()
	if err != nil {
		return false, -1
	}
	f := strings.Fields(string(out))
	if len(f) != 2 {
		return false, -1
	}
	code, _ := strconv.Atoi(f[1])
	return f[0] == "true", code
}

func logs(name string, n int) string {
	out, _ := exec.Command("docker", "logs", "--tail", strconv.Itoa(n), name).CombinedOutput()
	s := strings.TrimRight(string(out), "\n")
	if s == "" {
		return "   (no output)"
	}
	return indent(s)
}

type listen struct {
	port     int
	loopback bool
}

// listeningPorts reads the container's TCP listeners from /proc, which works
// in any Linux image that has `cat`.
func listeningPorts(ctx context.Context, name string) []listen {
	out, err := exec.CommandContext(ctx, "docker", "exec", name, "cat", "/proc/net/tcp", "/proc/net/tcp6").Output()
	if err != nil && len(out) == 0 {
		return nil
	}
	return parseProcNet(string(out))
}

func parseProcNet(s string) []listen {
	var ls []listen
	seen := map[listen]bool{}
	for _, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || f[3] != "0A" { // 0A = LISTEN
			continue
		}
		addr, portHex, ok := strings.Cut(f[1], ":")
		if !ok {
			continue
		}
		p, err := strconv.ParseInt(portHex, 16, 32)
		if err != nil {
			continue
		}
		l := listen{port: int(p), loopback: addr == "0100007F" || addr == "00000000000000000000000001000000"}
		if !seen[l] {
			seen[l] = true
			ls = append(ls, l)
		}
	}
	return ls
}

var nonImage = regexp.MustCompile(`[^a-z0-9_.-]+`)

func imageName(dir string) string {
	n := strings.Trim(nonImage.ReplaceAllString(strings.ToLower(filepath.Base(dir)), "-"), "-._")
	if n == "" {
		n = "app"
	}
	return n
}

func indent(s string) string {
	return "   " + strings.ReplaceAll(s, "\n", "\n   ")
}

// tailBuffer keeps the last max lines written to it.
type tailBuffer struct {
	max   int
	lines []string
	part  bytes.Buffer
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.part.Write(p)
	for {
		line, err := t.part.ReadString('\n')
		if err != nil {
			t.part.Reset()
			t.part.WriteString(line)
			break
		}
		t.lines = append(t.lines, strings.TrimRight(line, "\r\n"))
		if len(t.lines) > t.max {
			t.lines = t.lines[1:]
		}
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	ls := t.lines
	if t.part.Len() > 0 {
		ls = append(ls, t.part.String())
	}
	return indent(strings.Join(ls, "\n"))
}
