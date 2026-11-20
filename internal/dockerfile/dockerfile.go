// Package dockerfile detects what kind of project a repo is and writes a
// production Dockerfile for it, so `scarlet init` works on repos that have
// never been containerized.
package dockerfile

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Kinds of project we know how to containerize.
const (
	KindVite   = "vite"   // Vite SPA (React, Vue, Svelte, ...) built to static files
	KindNext   = "next"   // Next.js, served with `next start`
	KindNode   = "node"   // Node server with a start script
	KindGo     = "go"     // Go binary
	KindStatic = "static" // plain HTML/CSS/JS, no build step
)

// Plan describes a detected project and the files that containerize it.
type Plan struct {
	Kind   string
	Label  string // human description, e.g. "React + Vite static site (pnpm)"
	Dir    string // app directory relative to the repo root ("." for the root)
	Port   int    // port the generated image listens on (it also honors $PORT)
	Health string
	// Static is true when the image serves prebuilt files: runtime env vars
	// can't change it, so VITE_* style variables must exist at build time.
	Static bool
	Notes  []string

	Dockerfile   string
	Dockerignore string

	pm        packageManager
	dir       string // absolute
	goVersion string
	goPkg     string
}

// ErrUnknown means nothing recognizable was found.
var ErrUnknown = errors.New("couldn't tell what kind of project this is")

// Detect returns every containerizable app found at the repo root or one
// directory below it (e.g. frontend/, web/, server/), best guess first.
func Detect(root string) ([]Plan, error) {
	dirs := []string{"."}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() && !strings.HasPrefix(n, ".") && !skipDir[n] {
			dirs = append(dirs, n)
		}
	}
	var plans []Plan
	for _, d := range dirs {
		if p, ok, err := detectDir(root, d); err != nil {
			return nil, err
		} else if ok {
			plans = append(plans, p)
		}
	}
	if len(plans) == 0 {
		return nil, ErrUnknown
	}
	// Root first, then by kind preference.
	rank := map[string]int{KindNext: 0, KindVite: 1, KindNode: 2, KindGo: 3, KindStatic: 4}
	sort.SliceStable(plans, func(i, j int) bool {
		if (plans[i].Dir == ".") != (plans[j].Dir == ".") {
			return plans[i].Dir == "."
		}
		return rank[plans[i].Kind] < rank[plans[j].Kind]
	})
	for i := range plans {
		plans[i].render()
	}
	return plans, nil
}

var skipDir = map[string]bool{
	"node_modules": true, "dist": true, "build": true, "out": true, "public": true, "src": true,
	"vendor": true, "docs": true, "test": true, "tests": true, "scripts": true, "assets": true,
}

type pkgJSON struct {
	PackageManager  string            `json:"packageManager"`
	Scripts         map[string]string `json:"scripts"`
	Dependencies    map[string]string `json:"dependencies"`
	DevDependencies map[string]string `json:"devDependencies"`
}

func (p pkgJSON) has(dep string) bool {
	_, a := p.Dependencies[dep]
	_, b := p.DevDependencies[dep]
	return a || b
}

func detectDir(root, dir string) (Plan, bool, error) {
	abs := filepath.Join(root, dir)
	plan := Plan{Dir: dir, dir: abs, Health: "/"}

	if b, err := os.ReadFile(filepath.Join(abs, "package.json")); err == nil {
		var pj pkgJSON
		if err := json.Unmarshal(b, &pj); err != nil {
			return plan, false, fmt.Errorf("%s/package.json: %w", dir, err)
		}
		plan.pm = detectPM(abs, pj)
		switch {
		case pj.has("next"):
			plan.Kind, plan.Port = KindNext, 3000
			plan.Label = "Next.js app"
		case pj.has("vite") && strings.Contains(pj.Scripts["build"], "vite build") && !ssrFramework(pj):
			plan.Kind, plan.Port, plan.Static = KindVite, 8080, true
			plan.Label = frameworkName(pj) + " + Vite static site"
		case pj.Scripts["start"] != "":
			plan.Kind, plan.Port = KindNode, 3000
			plan.Label = "Node.js server"
			plan.Notes = append(plan.Notes, "Your server must listen on $PORT (scarlet sets it).")
		default:
			return plan, false, nil
		}
		plan.Label += " (" + plan.pm.name + ")"
		return plan, true, nil
	}

	if b, err := os.ReadFile(filepath.Join(abs, "go.mod")); err == nil {
		pkg, err := goMainPackage(abs)
		if err != nil {
			return plan, false, nil
		}
		plan.Kind, plan.Port, plan.Label = KindGo, 8080, "Go app"
		plan.goVersion = goVersion(string(b))
		plan.goPkg = pkg
		plan.Notes = append(plan.Notes, "Your server must listen on $PORT (scarlet sets it). Built with CGO disabled.")
		return plan, true, nil
	}

	if _, err := os.Stat(filepath.Join(abs, "index.html")); err == nil && dir == "." {
		plan.Kind, plan.Port, plan.Static, plan.Label = KindStatic, 8080, true, "Static HTML site"
		return plan, true, nil
	}
	return plan, false, nil
}

// ssrFramework catches Vite-based frameworks that need a server, not static hosting.
func ssrFramework(pj pkgJSON) bool {
	for _, d := range []string{"@sveltejs/kit", "@remix-run/dev", "@react-router/dev", "nuxt", "@solidjs/start", "@tanstack/react-start", "vike"} {
		if pj.has(d) {
			return true
		}
	}
	return false
}

func frameworkName(pj pkgJSON) string {
	for _, f := range []struct{ dep, name string }{
		{"react", "React"}, {"vue", "Vue"}, {"svelte", "Svelte"}, {"solid-js", "Solid"}, {"preact", "Preact"}, {"lit", "Lit"},
	} {
		if pj.has(f.dep) {
			return f.name
		}
	}
	return "JavaScript"
}

// ---- package managers ----

type packageManager struct {
	name     string // npm, pnpm, yarn, bun
	lockfile string // empty if none
	version  string // for pnpm/yarn when known
	berry    bool   // yarn 2+
}

func detectPM(dir string, pj pkgJSON) packageManager {
	exists := func(f string) bool { _, err := os.Stat(filepath.Join(dir, f)); return err == nil }
	if name, ver, ok := strings.Cut(pj.PackageManager, "@"); ok {
		pm := packageManager{name: name, version: strings.SplitN(ver, "+", 2)[0]}
		pm.lockfile = map[string]string{"npm": "package-lock.json", "pnpm": "pnpm-lock.yaml", "yarn": "yarn.lock", "bun": "bun.lock"}[name]
		if name == "bun" && !exists("bun.lock") && exists("bun.lockb") {
			pm.lockfile = "bun.lockb"
		}
		if !exists(pm.lockfile) {
			pm.lockfile = ""
		}
		pm.berry = name == "yarn" && !strings.HasPrefix(pm.version, "1.")
		return pm
	}
	switch {
	case exists("pnpm-lock.yaml"):
		return packageManager{name: "pnpm", lockfile: "pnpm-lock.yaml"}
	case exists("bun.lock"):
		return packageManager{name: "bun", lockfile: "bun.lock"}
	case exists("bun.lockb"):
		return packageManager{name: "bun", lockfile: "bun.lockb"}
	case exists("yarn.lock"):
		return packageManager{name: "yarn", lockfile: "yarn.lock", berry: exists(".yarnrc.yml")}
	case exists("package-lock.json"):
		return packageManager{name: "npm", lockfile: "package-lock.json"}
	}
	return packageManager{name: "npm"}
}

// install returns Dockerfile lines that install dependencies from manifests
// already copied into the image.
func (pm packageManager) install() string {
	switch pm.name {
	case "pnpm":
		v := pm.version
		if v == "" {
			v = "10"
		}
		frozen := ""
		if pm.lockfile != "" {
			frozen = " --frozen-lockfile"
		}
		return "RUN npm install -g pnpm@" + v + " && pnpm install" + frozen
	case "yarn":
		if pm.berry {
			return "RUN corepack enable && yarn install --immutable"
		}
		return "RUN yarn install --frozen-lockfile"
	case "bun":
		return "RUN npm install -g bun && bun install --frozen-lockfile"
	}
	if pm.lockfile != "" {
		return "RUN npm ci"
	}
	return "RUN npm install"
}

func (pm packageManager) run(script string) string {
	switch pm.name {
	case "pnpm", "bun":
		return pm.name + " run " + script
	case "yarn":
		return "yarn " + script
	}
	return "npm run " + script
}

// manifests lists the dependency files to copy before installing.
func (p *Plan) manifests() []string {
	files := []string{"package.json"}
	for _, f := range []string{p.pm.lockfile, ".npmrc", "pnpm-workspace.yaml", ".yarnrc.yml"} {
		if f == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(p.dir, f)); err == nil {
			files = append(files, f)
		}
	}
	if p.pm.berry {
		if _, err := os.Stat(filepath.Join(p.dir, ".yarn")); err == nil {
			files = append(files, ".yarn")
		}
	}
	return files
}

// ---- rendering ----

const nodeImage = "node:24-alpine"

func (p *Plan) src(rel string) string {
	if p.Dir == "." {
		return rel
	}
	return path.Join(p.Dir, rel)
}

func (p *Plan) copyManifests() string {
	var src []string
	for _, f := range p.manifests() {
		src = append(src, p.src(f))
	}
	if len(src) == 1 {
		return "COPY " + src[0] + " ./"
	}
	// JSON form handles any number of files and keeps paths literal.
	b, _ := json.Marshal(append(src, "./"))
	return "COPY " + string(b)
}

func (p *Plan) render() {
	header := fmt.Sprintf("# syntax=docker/dockerfile:1\n# Generated by scarlet for a %s. Edit freely: scarlet won't overwrite it.\n", p.Label)
	switch p.Kind {
	case KindVite:
		p.Dockerfile = header + fmt.Sprintf(`
# 1) Build the static site.
FROM %[1]s AS build
WORKDIR /app
%[2]s
%[3]s
COPY %[4]s ./
RUN %[5]s

# 2) Serve it with a tiny web server (falls back to index.html for client-side routes).
FROM caddy:2-alpine
COPY --from=build /app/%[6]s /srv
COPY <<"EOF" /etc/caddy/Caddyfile
{
	admin off
	auto_https off
}
:{$PORT:8080} {
	root * /srv
	encode zstd gzip
	@assets path /assets/*
	header @assets Cache-Control "public, max-age=31536000, immutable"
	try_files {path} /index.html
	file_server
}
EOF
ENV PORT=8080
EXPOSE 8080
`, nodeImage, p.copyManifests(), p.pm.install(), p.src("."), p.pm.run("build"), viteOutDir(p.dir))

	case KindNext:
		p.Dockerfile = header + fmt.Sprintf(`
FROM %[1]s AS build
WORKDIR /app
%[2]s
%[3]s
COPY %[4]s ./
ENV NEXT_TELEMETRY_DISABLED=1
RUN %[5]s

FROM %[1]s
WORKDIR /app
ENV NODE_ENV=production NEXT_TELEMETRY_DISABLED=1 PORT=3000
COPY --from=build /app ./
EXPOSE 3000
CMD ["sh", "-c", "exec node_modules/.bin/next start -p ${PORT:-3000}"]
`, nodeImage, p.copyManifests(), p.pm.install(), p.src("."), p.pm.run("build"))

	case KindNode:
		build := ""
		if p.hasScript("build") {
			build = "RUN " + p.pm.run("build") + "\n"
		}
		p.Dockerfile = header + fmt.Sprintf(`
FROM %[1]s
WORKDIR /app
%[2]s
%[3]s
COPY %[4]s ./
%[5]sENV NODE_ENV=production PORT=3000
EXPOSE 3000
CMD ["sh", "-c", "exec %[6]s"]
`, nodeImage, p.copyManifests(), p.pm.install(), p.src("."), build, p.pm.run("start"))

	case KindGo:
		p.Dockerfile = header + fmt.Sprintf(`
FROM golang:%[1]s-alpine AS build
WORKDIR /src
COPY %[2]s ./
RUN go mod download
COPY %[3]s ./
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/app %[4]s

FROM gcr.io/distroless/static-debian12
COPY --from=build /out/app /app
ENV PORT=8080
EXPOSE 8080
ENTRYPOINT ["/app"]
`, p.goVersion, p.src("go.*"), p.src("."), p.goPkg)

	case KindStatic:
		p.Dockerfile = header + `
FROM caddy:2-alpine
COPY . /srv
COPY <<"EOF" /etc/caddy/Caddyfile
{
	admin off
	auto_https off
}
:{$PORT:8080} {
	root * /srv
	encode zstd gzip
	file_server
}
EOF
ENV PORT=8080
EXPOSE 8080
`
	}

	ignore := []string{".git", ".github", "*.log", ".DS_Store", "Dockerfile", ".dockerignore"}
	switch p.Kind {
	case KindVite:
		// Vite bakes VITE_* values in at build time from .env files, and only
		// the built files reach the final image, so keep committed .env files.
		ignore = append(ignore, ".env*.local", "**/node_modules", "**/dist", "**/coverage")
	case KindNext:
		// .env.production may hold NEXT_PUBLIC_* build values; secrets come from the server at runtime.
		ignore = append(ignore, ".env", ".env*.local", "**/node_modules", "**/.next", "**/coverage")
	case KindNode:
		ignore = append(ignore, ".env", ".env.*", "!.env.example", "**/node_modules", "**/dist", "**/coverage")
	default:
		ignore = append(ignore, ".env", ".env.*", "!.env.example", "**/bin", "**/tmp")
	}
	p.Dockerignore = "# Generated by scarlet: keeps secrets and build junk out of the image.\n" + strings.Join(ignore, "\n") + "\n"
}

func (p *Plan) hasScript(name string) bool {
	b, err := os.ReadFile(filepath.Join(p.dir, "package.json"))
	if err != nil {
		return false
	}
	var pj pkgJSON
	_ = json.Unmarshal(b, &pj)
	return pj.Scripts[name] != ""
}

var outDirRe = regexp.MustCompile(`outDir\s*:\s*['"]([^'"]+)['"]`)

// viteOutDir reads build.outDir from vite.config.* (default dist).
func viteOutDir(dir string) string {
	for _, f := range []string{"vite.config.ts", "vite.config.js", "vite.config.mts", "vite.config.mjs"} {
		if b, err := os.ReadFile(filepath.Join(dir, f)); err == nil {
			if m := outDirRe.FindSubmatch(b); m != nil {
				return strings.TrimPrefix(string(m[1]), "./")
			}
		}
	}
	return "dist"
}

// ---- Go ----

var goVerRe = regexp.MustCompile(`(?m)^go\s+(\d+)\.(\d+)`)

func goVersion(mod string) string {
	if m := goVerRe.FindStringSubmatch(mod); m != nil {
		return m[1] + "." + m[2]
	}
	return "1"
}

var mainRe = regexp.MustCompile(`(?m)^package\s+main\b`)

func isMainDir(dir string) bool {
	files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		if b, err := os.ReadFile(f); err == nil && mainRe.Match(b) {
			return true
		}
	}
	return false
}

// goMainPackage finds the package to build: the module root, or a single cmd/<name>.
func goMainPackage(dir string) (string, error) {
	if isMainDir(dir) {
		return ".", nil
	}
	cmds, _ := filepath.Glob(filepath.Join(dir, "cmd", "*"))
	var mains []string
	for _, c := range cmds {
		if isMainDir(c) {
			mains = append(mains, "./cmd/"+filepath.Base(c))
		}
	}
	// Prefer the obvious server entrypoint when there are several.
	for _, m := range mains {
		if b := filepath.Base(m); b == "server" || b == "api" || b == "web" {
			return m, nil
		}
	}
	if len(mains) >= 1 {
		return mains[0], nil
	}
	return "", errors.New("no main package")
}

// Write creates the Dockerfile and (if missing) .dockerignore at the repo
// root. It returns the paths it wrote.
func (p *Plan) Write(root string) ([]string, error) {
	var written []string
	df := filepath.Join(root, "Dockerfile")
	if err := os.WriteFile(df, []byte(p.Dockerfile), 0o644); err != nil {
		return nil, err
	}
	written = append(written, df)
	di := filepath.Join(root, ".dockerignore")
	if _, err := os.Stat(di); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(di, []byte(p.Dockerignore), 0o644); err != nil {
			return nil, err
		}
		written = append(written, di)
	}
	return written, nil
}

// Missing reports whether the repo needs a generated Dockerfile: there is
// none, or it's empty.
func Missing(root string) bool {
	st, err := os.Stat(filepath.Join(root, "Dockerfile"))
	return err != nil || st.Size() == 0 || strings.TrimSpace(readFile(filepath.Join(root, "Dockerfile"))) == ""
}

func readFile(p string) string { b, _ := os.ReadFile(p); return string(b) }
