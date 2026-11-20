package dockerfile

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// write creates files under a temp repo.
func repo(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		p := filepath.Join(root, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

const vitePkg = `{"name":"site","scripts":{"dev":"vite","build":"tsc -b && vite build"},
"dependencies":{"react":"^19.0.0","react-dom":"^19.0.0"},"devDependencies":{"vite":"^8.0.0","typescript":"~6.0.0"}}`

func TestDetect(t *testing.T) {
	cases := []struct {
		name     string
		files    map[string]string
		kind     string
		dir      string
		label    string
		port     int
		contains []string
	}{
		{
			name: "react vite with pnpm (like artefak-works)",
			files: map[string]string{"package.json": vitePkg, "pnpm-lock.yaml": "lockfileVersion: '9.0'\n",
				"vite.config.ts": "export default defineConfig({ plugins: [react()] })", "index.html": "<div id=root>"},
			kind: KindVite, dir: ".", label: "React + Vite static site (pnpm)", port: 8080,
			contains: []string{"pnpm install --frozen-lockfile", "pnpm run build", "COPY --from=build /app/dist /srv",
				`COPY ["package.json","pnpm-lock.yaml","./"]`, "try_files {path} /index.html", "FROM caddy:2-alpine"},
		},
		{
			name: "vite in a subfolder with npm and custom outDir",
			files: map[string]string{"frontend/package.json": vitePkg, "frontend/package-lock.json": "{}",
				"frontend/vite.config.js": "export default { build: { outDir: './build' } }", "README.md": "hi"},
			kind: KindVite, dir: "frontend", port: 8080,
			contains: []string{"RUN npm ci", `COPY ["frontend/package.json","frontend/package-lock.json","./"]`,
				"COPY frontend ./", "COPY --from=build /app/build /srv"},
		},
		{
			name:  "sveltekit is not treated as a static vite site",
			files: map[string]string{"package.json": `{"scripts":{"build":"vite build","start":"node build"},"devDependencies":{"vite":"6","@sveltejs/kit":"2"}}`},
			kind:  KindNode, dir: ".", port: 3000,
		},
		{
			name:  "next with yarn classic",
			files: map[string]string{"package.json": `{"scripts":{"build":"next build","start":"next start"},"dependencies":{"next":"15","react":"19"}}`, "yarn.lock": ""},
			kind:  KindNext, dir: ".", label: "Next.js app (yarn)", port: 3000,
			contains: []string{"yarn install --frozen-lockfile", "yarn build", "next start -p ${PORT:-3000}"},
		},
		{
			name:  "node server with packageManager pin",
			files: map[string]string{"package.json": `{"packageManager":"pnpm@9.15.0","scripts":{"start":"node server.js"}}`, "pnpm-lock.yaml": ""},
			kind:  KindNode, dir: ".", port: 3000,
			contains: []string{"npm install -g pnpm@9.15.0", `exec pnpm run start`},
		},
		{
			name:  "go with cmd/server",
			files: map[string]string{"go.mod": "module x\n\ngo 1.26.3\n", "cmd/server/main.go": "package main\nfunc main(){}", "cmd/tool/main.go": "package main\nfunc main(){}", "internal/a/a.go": "package a"},
			kind:  KindGo, dir: ".", port: 8080,
			contains: []string{"FROM golang:1.26-alpine", "go build -trimpath -ldflags=\"-s -w\" -o /out/app ./cmd/server", "distroless"},
		},
		{
			name:  "plain html",
			files: map[string]string{"index.html": "<h1>hi</h1>", "style.css": ""},
			kind:  KindStatic, dir: ".", port: 8080,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			plans, err := Detect(repo(t, c.files))
			if err != nil {
				t.Fatal(err)
			}
			p := plans[0]
			if p.Kind != c.kind || p.Dir != c.dir || p.Port != c.port {
				t.Fatalf("got kind=%s dir=%s port=%d, want %s %s %d", p.Kind, p.Dir, p.Port, c.kind, c.dir, c.port)
			}
			if c.label != "" && p.Label != c.label {
				t.Errorf("label = %q, want %q", p.Label, c.label)
			}
			for _, want := range c.contains {
				if !strings.Contains(p.Dockerfile, want) {
					t.Errorf("Dockerfile missing %q:\n%s", want, p.Dockerfile)
				}
			}
			if !strings.Contains(p.Dockerignore, ".env") {
				t.Error(".dockerignore must keep .env files out of the image")
			}
		})
	}
}

func TestUnknownAndMissing(t *testing.T) {
	if _, err := Detect(repo(t, map[string]string{"README.md": "x"})); err != ErrUnknown {
		t.Fatalf("want ErrUnknown, got %v", err)
	}
	root := repo(t, map[string]string{"Dockerfile": ""})
	if !Missing(root) {
		t.Error("an empty Dockerfile should count as missing")
	}
	root = repo(t, map[string]string{"Dockerfile": "FROM scratch\n"})
	if Missing(root) {
		t.Error("a real Dockerfile isn't missing")
	}
}

func TestWriteKeepsExistingDockerignore(t *testing.T) {
	root := repo(t, map[string]string{"index.html": "x", ".dockerignore": "custom\n"})
	plans, _ := Detect(root)
	written, err := plans[0].Write(root)
	if err != nil || len(written) != 1 {
		t.Fatalf("written=%v err=%v", written, err)
	}
	if b, _ := os.ReadFile(filepath.Join(root, ".dockerignore")); string(b) != "custom\n" {
		t.Fatal("existing .dockerignore was overwritten")
	}
}

// TestBuildImages builds and runs each generated image with real Docker.
// Opt-in: SCARLET_E2E=1 go test ./internal/dockerfile -run Build -v
func TestBuildImages(t *testing.T) {
	if os.Getenv("SCARLET_E2E") != "1" {
		t.Skip("set SCARLET_E2E=1 to build images with Docker")
	}
	fixtures := map[string]map[string]string{
		"vite-pnpm": {
			"package.json": `{"name":"site","private":true,"type":"module","scripts":{"build":"vite build"},"devDependencies":{"vite":"^7.0.0"}}`,
			"index.html":   `<!doctype html><html><body><h1>hello from vite</h1><script type="module" src="/main.js"></script></body></html>`,
			"main.js":      `document.body.dataset.ok = "1"`,
		},
		"node-npm": {
			"package.json": `{"name":"srv","scripts":{"start":"node server.js"}}`,
			"server.js":    `require("http").createServer((q,s)=>s.end("hello from node")).listen(process.env.PORT)`,
		},
		"go": {
			"go.mod":  "module hello\n\ngo 1.24\n",
			"main.go": "package main\nimport (\"net/http\";\"os\")\nfunc main(){http.HandleFunc(\"/\",func(w http.ResponseWriter,r *http.Request){w.Write([]byte(\"hello from go\"))});http.ListenAndServe(\":\"+os.Getenv(\"PORT\"),nil)}\n",
		},
		"static": {"index.html": "hello from static"},
	}
	for name, files := range fixtures {
		t.Run(name, func(t *testing.T) {
			root := repo(t, files)
			if name == "vite-pnpm" { // generate a real lockfile so --frozen-lockfile is exercised
				out, err := exec.Command("docker", "run", "--rm", "-v", root+":/app", "-w", "/app", "node:24-alpine",
					"sh", "-c", "npm i -g pnpm@10 >/dev/null && pnpm install --lockfile-only >/dev/null").CombinedOutput()
				if err != nil {
					t.Fatalf("lockfile: %v\n%s", err, out)
				}
			}
			plans, err := Detect(root)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := plans[0].Write(root); err != nil {
				t.Fatal(err)
			}
			img := "scarlet-gen-test:" + name
			if out, err := exec.Command("docker", "build", "-q", "-t", img, root).CombinedOutput(); err != nil {
				t.Fatalf("build failed: %v\n%s\nDockerfile:\n%s", err, out, plans[0].Dockerfile)
			}
			defer exec.Command("docker", "rmi", "-f", img).Run()
			// Run like scarlet does: PORT set to the app's port.
			cname := "scarlet-gen-test-" + name
			exec.Command("docker", "rm", "-f", cname).Run()
			if out, err := exec.Command("docker", "run", "-d", "--name", cname, "-e", "PORT=4321", "-p", "127.0.0.1::4321", img).CombinedOutput(); err != nil {
				t.Fatalf("run: %v\n%s", err, out)
			}
			defer exec.Command("docker", "rm", "-f", cname).Run()
			hp, _ := exec.Command("docker", "port", cname, "4321").Output()
			addr := strings.TrimSpace(strings.Split(string(hp), "\n")[0])
			var body string
			for i := 0; i < 30; i++ {
				out, err := exec.Command("curl", "-fsS", "http://"+addr+"/").CombinedOutput()
				if err == nil {
					body = string(out)
					break
				}
				time.Sleep(500 * time.Millisecond)
			}
			if !strings.Contains(body, "hello from") {
				logs, _ := exec.Command("docker", "logs", cname).CombinedOutput()
				t.Fatalf("got %q from %s\nlogs:\n%s", body, addr, logs)
			}
			if name == "vite-pnpm" { // SPA fallback: unknown routes serve index.html
				out, err := exec.Command("curl", "-fsS", "http://"+addr+"/some/client/route").CombinedOutput()
				if err != nil || !strings.Contains(string(out), "hello from vite") {
					t.Fatalf("SPA fallback failed: %v %s", err, out)
				}
			}
		})
	}
}
