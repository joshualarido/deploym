// Package vps runs scarlet's operations on a server over the system ssh
// client, so the user's ~/.ssh/config, agent and known_hosts all just work.
package vps

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"

	"scarlet/internal/config"
)

// Root is where scarlet keeps its state on the server.
var Root = "/opt/scarlet" // var so tests can point it elsewhere

func sshArgs(s config.Server, interactive bool) []string {
	args := []string{"-o", "ConnectTimeout=10"}
	if !interactive {
		// Never hang on a password prompt in non-interactive mode.
		args = append(args, "-o", "BatchMode=yes")
	} else {
		args = append(args, "-t")
	}
	if s.Port != 0 && s.Port != 22 {
		args = append(args, "-p", strconv.Itoa(s.Port))
	}
	return append(args, s.Target())
}

// Quote single-quotes s for a POSIX shell.
func Quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// buildScript prefixes body with strict mode and the given variables.
func buildScript(vars map[string]string, body string) string {
	var b strings.Builder
	b.WriteString("set -euo pipefail\n")
	b.WriteString("ROOT=" + Quote(Root) + "\n")
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		b.WriteString(k + "=" + Quote(vars[k]) + "\n")
	}
	b.WriteString(body)
	return b.String()
}

// ExitError carries the remote script's exit code and stderr.
type ExitError struct {
	Code   int
	Stderr string
}

func (e *ExitError) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if msg == "" {
		msg = "remote command failed"
	}
	if e.Code == 255 {
		return "ssh connection failed: " + msg
	}
	return msg
}

// errNoSSH replaces exec's bare "executable file not found" when there's no ssh client.
var errNoSSH = errors.New("no `ssh` client found on PATH. On Windows, install it under Settings → System → Optional features → OpenSSH Client")

func wrapErr(err error, stderr string) error {
	if errors.Is(err, exec.ErrNotFound) {
		return errNoSSH
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return &ExitError{Code: ee.ExitCode(), Stderr: stderr}
	}
	return err
}

// runScript pipes script into `bash -s` on the server. Tests swap it for local bash.
var runScript = func(ctx context.Context, s config.Server, script string, stdout, stderr io.Writer) error {
	cmd := exec.CommandContext(ctx, "ssh", append(sshArgs(s, false), "bash", "-s")...)
	cmd.Stdin = strings.NewReader(script)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	return cmd.Run()
}

// Run executes script via `bash -s` and returns stdout.
func Run(ctx context.Context, s config.Server, script string) (string, error) {
	var out, errb bytes.Buffer
	if err := runScript(ctx, s, script, &out, &errb); err != nil {
		return out.String(), wrapErr(err, errb.String())
	}
	return out.String(), nil
}

// Stream executes script and writes stdout+stderr to w as it arrives.
func Stream(ctx context.Context, s config.Server, script string, w io.Writer) error {
	var errb bytes.Buffer
	sw := &syncWriter{w: w}
	if err := runScript(ctx, s, script, sw, io.MultiWriter(sw, &errb)); err != nil {
		return wrapErr(err, lastLine(errb.String()))
	}
	return nil
}

// Interactive uploads script to a temp file and runs it with a TTY attached
// to the user's terminal (needed for sudo prompts and `logs -f`).
func Interactive(s config.Server, script string) error { return interactive(s, script) }

// interactive is swappable so tests can run setup without a TTY.
var interactive = func(s config.Server, script string) error {
	tmp := fmt.Sprintf("/tmp/scarlet-%d.sh", os.Getpid())
	if err := Upload(context.Background(), s, tmp, []byte(script), 0o700); err != nil {
		return err
	}
	remote := fmt.Sprintf("bash %s; rc=$?; rm -f %s; exit $rc", tmp, tmp)
	cmd := exec.Command("ssh", append(sshArgs(s, true), remote)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return wrapErr(err, "")
	}
	return nil
}

// Upload writes content to path on the server, creating parent dirs.
func Upload(ctx context.Context, s config.Server, path string, content []byte, mode os.FileMode) error {
	// Content travels base64-encoded inside the script, so uploads use the
	// same single `bash -s` transport as everything else.
	script := fmt.Sprintf("set -e\numask 077\nmkdir -p \"$(dirname %[1]s)\"\nbase64 -d > %[1]s.tmp <<'SCARLET_EOF'\n%[3]s\nSCARLET_EOF\nchmod %[2]o %[1]s.tmp\nmv %[1]s.tmp %[1]s\n",
		Quote(path), mode, wrap76(base64.StdEncoding.EncodeToString(content)))
	_, err := Run(ctx, s, script)
	return err
}

func wrap76(s string) string {
	var b strings.Builder
	for len(s) > 76 {
		b.WriteString(s[:76] + "\n")
		s = s[76:]
	}
	b.WriteString(s)
	return b.String()
}

// Ping checks that non-interactive ssh works.
func Ping(ctx context.Context, s config.Server) error {
	_, err := Run(ctx, s, "true\n")
	return err
}

// syncWriter serializes writes: ssh's stdout and stderr are copied from
// separate goroutines into the same destination.
type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			return strings.TrimPrefix(l, "!! ")
		}
	}
	return ""
}
