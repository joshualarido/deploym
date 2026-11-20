package check

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

// dockerfile is the part of a Dockerfile the checks care about: the final
// stage, which is what runs on the server.
type dockerfile struct {
	Cmd, Entrypoint []string // exec form, or ["/bin/sh", "-c", text] for shell form
	CmdShell        bool     // CMD (or ENTRYPOINT) used shell form
	Expose          []int
	Volumes         []string
	Env             map[string]string // ARG defaults and ENV values
}

var instrRe = regexp.MustCompile(`^\s*([A-Za-z]+)\s+(.*)$`)

func parseDockerfile(p string) (*dockerfile, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	df := &dockerfile{Env: map[string]string{}}
	for _, line := range logicalLines(string(b)) {
		m := instrRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		arg := strings.TrimSpace(m[2])
		switch strings.ToUpper(m[1]) {
		case "FROM": // a new stage: forget everything but build args
			*df = dockerfile{Env: map[string]string{}}
		case "CMD":
			df.Cmd, df.CmdShell = parseCommand(arg)
		case "ENTRYPOINT":
			var shell bool
			df.Entrypoint, shell = parseCommand(arg)
			df.CmdShell = df.CmdShell || shell
		case "EXPOSE":
			for _, f := range strings.Fields(arg) {
				f, _, _ = strings.Cut(f, "/")
				if n := atoi(f); n > 0 {
					df.Expose = append(df.Expose, n)
				}
			}
		case "VOLUME":
			var vs []string
			if json.Unmarshal([]byte(arg), &vs) != nil {
				vs = strings.Fields(arg)
			}
			df.Volumes = append(df.Volumes, vs...)
		case "ARG", "ENV":
			for k, v := range parseAssignments(arg) {
				df.Env[k] = v
			}
		}
	}
	return df, nil
}

// logicalLines joins backslash continuations and drops comments.
func logicalLines(s string) []string {
	var out []string
	var cur strings.Builder
	for _, l := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "#") {
			continue
		}
		if strings.HasSuffix(t, "\\") {
			cur.WriteString(strings.TrimSuffix(t, "\\") + " ")
			continue
		}
		cur.WriteString(t)
		if cur.Len() > 0 {
			out = append(out, cur.String())
		}
		cur.Reset()
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func parseCommand(arg string) ([]string, bool) {
	var argv []string
	if strings.HasPrefix(arg, "[") && json.Unmarshal([]byte(arg), &argv) == nil {
		return argv, false
	}
	return []string{"/bin/sh", "-c", arg}, true
}

// parseAssignments reads `K=V K2="V 2"` (or the legacy `K V`).
func parseAssignments(s string) map[string]string {
	out := map[string]string{}
	if !strings.Contains(s, "=") {
		if k, v, ok := strings.Cut(s, " "); ok {
			out[k] = strings.TrimSpace(v)
		} else if s != "" {
			out[s] = ""
		}
		return out
	}
	for _, f := range splitQuoted(s) {
		k, v, _ := strings.Cut(f, "=")
		out[k] = unquote(v)
	}
	return out
}

func splitQuoted(s string) []string {
	var out []string
	var cur strings.Builder
	var q rune
	for _, r := range s {
		switch {
		case q != 0:
			if r == q {
				q = 0
			}
			cur.WriteRune(r)
		case r == '"' || r == '\'':
			q = r
			cur.WriteRune(r)
		case r == ' ' || r == '\t':
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func unquote(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		return v[1 : len(v)-1]
	}
	return v
}

// commandLine is the full command the container runs, as one string.
func (d *dockerfile) commandLine() string {
	return strings.Join(append(append([]string{}, d.Entrypoint...), d.Cmd...), " ")
}

// ---- env files ----

// readEnvFile parses KEY=VALUE lines the way `docker run --env-file` does,
// plus the quotes and `export` people put in .env files anyway.
func readEnvFile(p string) (map[string]string, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		l = strings.TrimPrefix(l, "export ")
		if k, v, ok := strings.Cut(l, "="); ok {
			out[strings.TrimSpace(k)] = unquote(v)
		}
	}
	return out, nil
}

// EnvFileCandidates are the files, relative to the repo root, scarlet treats
// as env's env file. A bare .env is left out on purpose: it's usually local
// dev config and shouldn't end up on a server, least of all production.
func EnvFileCandidates(env string) []string {
	return []string{env + ".env", ".env." + env}
}

// DetectEnvFile returns the first candidate for env that exists in root.
func DetectEnvFile(root, env string) string {
	for _, c := range EnvFileCandidates(env) {
		if fi, err := os.Stat(filepath.Join(root, c)); err == nil && fi.Mode().IsRegular() {
			return c
		}
	}
	return ""
}

// dockerignored roughly reports whether name (a file at the context root)
// is excluded by .dockerignore.
func dockerignored(context, name string) bool {
	b, err := os.ReadFile(filepath.Join(context, ".dockerignore"))
	if err != nil {
		return false
	}
	ignored := false
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		neg := strings.HasPrefix(l, "!")
		pat := strings.TrimPrefix(strings.TrimPrefix(l, "!"), "/")
		if ok, _ := path.Match(pat, name); ok {
			ignored = !neg
		}
	}
	return ignored
}

func atoi(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0
		}
		n = n*10 + int(r-'0')
	}
	return n
}
