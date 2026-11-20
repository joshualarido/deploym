package check

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDevServer(t *testing.T) {
	scripts := map[string]string{"dev": "vite", "start": "node dist/index.js", "serve": "vite preview", "watch": "tsx watch src/index.ts"}
	cases := map[string]string{
		"npm run dev -- --host 0.0.0.0":      "Vite dev server",
		"npm start":                          "",
		"npm run serve":                      "",
		"pnpm watch":                         "file watcher",
		"/bin/sh -c npx vite --host":         "Vite dev server",
		"node_modules/.bin/vite build":       "",
		"next start":                         "",
		"next dev -p 3000":                   "next dev",
		"node dist/index.js":                 "",
		"node --watch server.js":             "file watcher",
		"nodemon src/index.js":               "file watcher",
		"uvicorn app:app --reload":           "--reload",
		"python manage.py runserver 0.0.0.0": "runserver",
		"gunicorn app:app":                   "",
	}
	for cmd, want := range cases {
		got := devServer(cmd, scripts)
		if (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("devServer(%q) = %q, want it to mention %q", cmd, got, want)
		}
	}
	if got := devServer("npm run dev", scripts); !strings.Contains(got, "via `npm run dev`") {
		t.Errorf("should name the script: %q", got)
	}
	if got := devServer("npm run dev", nil); got == "" {
		t.Error("an unresolvable dev script is still a dev server")
	}
}

func TestParseDockerfileFinalStage(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "Dockerfile")
	os.WriteFile(p, []byte(`FROM node:22 AS build
EXPOSE 9999
CMD ["npm", "run", "dev"]

FROM node:22-slim
ARG VITE_API_URL=https://api.example.com
ENV NODE_ENV=production \
    PORT=3000
# a comment
VOLUME /app/data
EXPOSE 3000/tcp
CMD node dist/index.js
`), 0o644)
	df, err := parseDockerfile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !df.CmdShell || df.commandLine() != "/bin/sh -c node dist/index.js" {
		t.Errorf("cmd = %q shell=%v", df.commandLine(), df.CmdShell)
	}
	if len(df.Expose) != 1 || df.Expose[0] != 3000 {
		t.Errorf("expose = %v (the build stage's must be ignored)", df.Expose)
	}
	if df.Env["VITE_API_URL"] != "https://api.example.com" || df.Env["PORT"] != "3000" || df.Env["NODE_ENV"] != "production" {
		t.Errorf("env = %v", df.Env)
	}
	if len(df.Volumes) != 1 || df.Volumes[0] != "/app/data" {
		t.Errorf("volumes = %v", df.Volumes)
	}
}

func TestDBPath(t *testing.T) {
	cases := map[string]string{
		"file:/app/data/app.db":         "/app/data/app.db",
		"file:./dev.db":                 "./dev.db",
		"file:/app/data/app.db?mode=rw": "/app/data/app.db",
		"sqlite:////data/x.sqlite":      "//data/x.sqlite",
		"sqlite:///data/x.sqlite":       "/data/x.sqlite",
		"sqlite::memory:":               "",
		"postgres://u@h/db":             "",
	}
	for in, want := range cases {
		if got := dbPath(in); got != want {
			t.Errorf("dbPath(%q) = %q, want %q", in, got, want)
		}
	}
	vols := []Volume{{Name: "data", Path: "/app/data"}}
	if !covered("/app/data/app.db", vols) || !covered("/app/data", vols) || covered("/app/database.db", vols) {
		t.Error("covered() is wrong about /app/data")
	}
}

func byID(rs []Result) map[string]Result {
	m := map[string]Result{}
	for _, r := range rs {
		m[r.ID] = r
	}
	return m
}

func TestStaticChecks(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "prisma", "migrations"), 0o755)
	os.WriteFile(filepath.Join(dir, "package.json"), []byte(`{"scripts":{"dev":"vite"}}`), 0o644)
	os.WriteFile(filepath.Join(dir, ".env.production"), []byte("VITE_API_URL=https://api.example.com\n"), 0o644)
	os.WriteFile(filepath.Join(dir, ".env"), []byte("VITE_API_URL=http://localhost:3000\n"), 0o644)
	os.WriteFile(filepath.Join(dir, ".dockerignore"), []byte("node_modules\n.env\n"), 0o644)
	df := &dockerfile{Cmd: []string{"npm", "run", "dev"}, Env: map[string]string{}, Volumes: []string{"/cache"}}
	o := &Options{Context: dir}
	env := map[string]string{"DATABASE_URL": "file:/app/data/app.db"}

	rs := byID(staticChecks(o, df, env))
	for id, want := range map[string]string{"dev-server": Fail, "state": Fail, "migrations": Fail, "build-env": Warn, "env-file": Warn} {
		if rs[id].Status != want {
			t.Errorf("%s = %s (%s), want %s", id, rs[id].Status, rs[id].Message, want)
		}
	}
	if !strings.Contains(rs["state"].Message, "VOLUME /cache") {
		t.Errorf("state should mention the anonymous VOLUME: %s", rs["state"].Message)
	}
	if strings.Contains(rs["build-env"].Message, "localhost") {
		t.Errorf("a .dockerignored .env must not count: %s", rs["build-env"].Message)
	}

	// fixed: production command, volumes declared, release set
	df = &dockerfile{Cmd: []string{"node", "dist/index.js"}, Env: map[string]string{}, Volumes: []string{"/app/data"}}
	o = &Options{Context: t.TempDir(), EnvFile: "x", Release: "npx prisma migrate deploy",
		Volumes: []Volume{{Name: "data", Path: "/app/data"}}}
	rs = byID(staticChecks(o, df, env))
	for _, id := range []string{"dev-server", "state"} {
		if rs[id].Status != Pass {
			t.Errorf("%s = %s: %s", id, rs[id].Status, rs[id].Message)
		}
	}
	for _, id := range []string{"migrations", "build-env", "env-file"} {
		if _, ok := rs[id]; ok {
			t.Errorf("%s should not be reported: %+v", id, rs[id])
		}
	}
}

func TestParseProcNet(t *testing.T) {
	in := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000:1435 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 1 1 0000000000000000 100 0 0 10 0
   1: 0100007F:0BB8 00000000:0000 0A 00000000:00000000 00:00000000 00000000  1000        0 2 1 0000000000000000 100 0 0 10 0
   2: 0100007F:0BB8 0100007F:A000 01 00000000:00000000 00:00000000 00000000  1000        0 3 1 0000000000000000 100 0 0 10 0
  sl  local_address                         remote_address                        st
   0: 00000000000000000000000000000000:1F90 00000000000000000000000000000000:0000 0A 00000000:00000000
`
	got := parseProcNet(in)
	want := []listen{{5173, false}, {3000, true}, {8080, false}}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("[%d] = %v, want %v", i, got[i], want[i])
		}
	}
}

func TestDetectEnvFile(t *testing.T) {
	touch := func(dir, name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("A=1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cases := []struct {
		name  string
		files []string
		env   string
		want  string
	}{
		{"none", nil, "staging", ""},
		{"env-dot-file", []string{"staging.env"}, "staging", "staging.env"},
		{"dotenv-suffix", []string{".env.production"}, "production", ".env.production"},
		{"prefers env-dot-file", []string{".env.staging", "staging.env"}, "staging", "staging.env"},
		{"ignores bare .env", []string{".env"}, "production", ""},
		{"ignores other env", []string{"staging.env"}, "production", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, f := range c.files {
				touch(dir, f)
			}
			if got := DetectEnvFile(dir, c.env); got != c.want {
				t.Errorf("DetectEnvFile(%q) = %q, want %q", c.env, got, c.want)
			}
		})
	}
	t.Run("ignores directories", func(t *testing.T) {
		dir := t.TempDir()
		os.Mkdir(filepath.Join(dir, "staging.env"), 0o755)
		if got := DetectEnvFile(dir, "staging"); got != "" {
			t.Errorf("got %q, want empty", got)
		}
	})
}

func TestTailBuffer(t *testing.T) {
	tb := &tailBuffer{max: 2}
	tb.Write([]byte("a\nb\nc"))
	tb.Write([]byte("d\ne\n"))
	if got := tb.String(); got != "   cd\n   e" {
		t.Errorf("tail = %q", got)
	}
}

func TestSuggest(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "staging.env")
	os.WriteFile(f, []byte("DATABASE_URL=file:/app/data/app.db\nCACHE_DB=sqlite:////var/cache/c.db\nOTHER=file:./x.db\n"), 0o600)
	got := SuggestVolumes(f)
	if len(got) != 2 || got[0] != "data:/var/cache" || got[1] != "data2:/app/data" {
		t.Errorf("SuggestVolumes = %v", got)
	}
	if SuggestRelease(dir) != "" {
		t.Error("no migrations, no release")
	}
	os.MkdirAll(filepath.Join(dir, "prisma", "migrations"), 0o755)
	if got := SuggestRelease(dir); got != "npx prisma migrate deploy" {
		t.Errorf("SuggestRelease = %q", got)
	}
}
