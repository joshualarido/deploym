package check

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// devServer reports what dev server or file watcher cmd starts, if any.
// `npm run x` / `yarn x` / `pnpm x` are resolved through package.json.
func devServer(cmd string, scripts map[string]string) string {
	words := strings.FieldsFunc(cmd, func(r rune) bool {
		return r == ' ' || r == '\t' || r == ';' || r == '&' || r == '|' || r == '"' || r == '\'' || r == '(' || r == ')'
	})
	for i, w := range words {
		w = path.Base(w)
		next := ""
		if i+1 < len(words) {
			next = words[i+1]
		}
		switch w {
		case "vite":
			if next != "build" && next != "preview" && next != "optimize" {
				return "the Vite dev server (`vite`)"
			}
		case "next", "nuxt", "nuxi", "astro", "remix":
			if next == "dev" {
				return "a dev server (`" + w + " dev`)"
			}
		case "ng", "vue-cli-service":
			if next == "serve" {
				return "a dev server (`" + w + " serve`)"
			}
		case "react-scripts":
			if next == "start" {
				return "the Create React App dev server (`react-scripts start`)"
			}
		case "nodemon", "ts-node-dev", "webpack-dev-server", "vite-node":
			return "a file watcher (`" + w + "`)"
		case "tsx", "node", "deno":
			if next == "watch" || next == "--watch" {
				return "a file watcher (`" + w + " " + next + "`)"
			}
		case "--reload":
			return "auto-reload (`--reload`)"
		case "runserver":
			return "Django's dev server (`manage.py runserver`)"
		case "flask":
			if next == "run" {
				return "Flask's dev server (`flask run`)"
			}
		case "npm", "pnpm", "yarn", "bun":
			script, how := next, w+" "+next
			if script == "run" || script == "run-script" {
				if i+2 < len(words) {
					script = words[i+2]
					how += " " + script
				} else {
					script = ""
				}
			}
			if script == "" || strings.HasPrefix(script, "-") {
				continue
			}
			if body, ok := scripts[script]; ok {
				if what := devServer(body, nil); what != "" {
					return what + " via `" + how + "`"
				}
			} else if scripts == nil && (script == "dev" || script == "develop" || script == "watch") {
				return "a dev script (`" + how + "`)"
			}
		}
	}
	return ""
}

func packageScripts(dir string) map[string]string {
	b, err := os.ReadFile(filepath.Join(dir, "package.json"))
	if err != nil {
		return nil
	}
	var pj struct {
		Scripts map[string]string `json:"scripts"`
	}
	if json.Unmarshal(b, &pj) != nil {
		return nil
	}
	return pj.Scripts
}

// dbPath extracts the file path from a SQLite URL, or "" if v isn't one.
func dbPath(v string) string {
	for _, p := range []string{"sqlite:///", "sqlite://", "sqlite:", "file:"} {
		if strings.HasPrefix(v, p) {
			rest := strings.TrimPrefix(v, p)
			if p == "sqlite:///" {
				rest = "/" + rest
			}
			rest, _, _ = strings.Cut(rest, "?")
			if rest == "" || rest == ":memory:" {
				return ""
			}
			return rest
		}
	}
	return ""
}

func covered(p string, vols []Volume) bool {
	p = path.Clean(p)
	for _, v := range vols {
		if p == v.Path || strings.HasPrefix(p, strings.TrimSuffix(v.Path, "/")+"/") {
			return true
		}
	}
	return false
}

// migrationTool is a migrations setup scarlet recognises. sure means the
// marker only exists when there are migrations to run (so not running them
// is a failure); otherwise it's a warning.
type migrationTool struct {
	name, marker, release string
	sure                  bool
}

var migrationTools = []migrationTool{
	{"Prisma", "prisma/migrations", "npx prisma migrate deploy", true},
	{"Drizzle", "drizzle/meta/_journal.json", "npx drizzle-kit migrate", true},
	{"Rails", "db/migrate", "bin/rails db:migrate", true},
	{"Alembic", "alembic.ini", "alembic upgrade head", true},
	{"Django", "manage.py", "python manage.py migrate", false},
	{"Knex", "knexfile.js", "npx knex migrate:latest", false},
	{"Knex", "knexfile.ts", "npx knex migrate:latest", false},
}

// staticChecks inspect files only, so they run even without Docker.
func staticChecks(o *Options, df *dockerfile, env map[string]string) []Result {
	var rs []Result
	cmd := df.commandLine()

	// dev-server
	if what := devServer(cmd, packageScripts(o.Context)); what != "" {
		rs = append(rs, fail("dev-server", "The container runs "+what+", not a production server.",
			"Build the app in the image and run the production server. A static site gets a build stage plus a static file server; a Node app runs `node <built entry>`."))
	} else {
		rs = append(rs, pass("dev-server", "Runs a production command: "+short(cmd, 80)))
	}

	// state
	var stateIssues []string
	keys := sortedKeys(env)
	for _, k := range keys {
		p := dbPath(env[k])
		if p == "" {
			continue
		}
		switch {
		case !strings.HasPrefix(p, "/"):
			stateIssues = append(stateIssues, fmt.Sprintf("%s points at a relative path (%s), which lives in the container and is lost on every deploy", k, p))
		case !covered(p, o.Volumes):
			stateIssues = append(stateIssues, fmt.Sprintf("%s=%s isn't inside a declared volume, so the database is lost on every deploy", k, env[k]))
		}
	}
	for _, v := range df.Volumes {
		if !covered(v, o.Volumes) {
			stateIssues = append(stateIssues, fmt.Sprintf("the Dockerfile declares VOLUME %s, which becomes an anonymous volume and is lost on every deploy", v))
		}
	}
	if len(stateIssues) > 0 {
		rs = append(rs, fail("state", strings.Join(stateIssues, "; ")+".",
			"Keep data in one directory (e.g. /app/data, writable by the runtime user), use an absolute path to it, and declare a volume like data:/app/data."))
	} else {
		rs = append(rs, pass("state", "No data written outside declared volumes (that scarlet can see)"))
	}

	// migrations
	if o.Release == "" && !strings.Contains(cmd, "migrate") {
		for _, t := range migrationTools {
			if _, err := os.Stat(filepath.Join(o.Context, t.marker)); err == nil {
				res := warn
				if t.sure {
					res = fail
				}
				rs = append(rs, res("migrations", fmt.Sprintf("Found %s migrations (%s) but no release command, so they never run on deploy and the app starts against an unmigrated database.", t.name, t.marker),
					fmt.Sprintf("Set the release command to `%s` and make sure the runtime image contains the migrate tool and the migration files.", t.release)))
				break
			}
		}
	}

	// build-env: environment-specific URLs baked into the image
	var baked []string
	for _, k := range sortedKeys(df.Env) {
		if publicPrefix(k) && strings.Contains(df.Env[k], "://") {
			baked = append(baked, "Dockerfile sets "+k+"="+df.Env[k])
		}
	}
	for _, f := range []string{".env", ".env.production", ".env.local", ".env.production.local"} {
		if dockerignored(o.Context, f) {
			continue
		}
		vals, err := readEnvFile(filepath.Join(o.Context, f))
		if err != nil {
			continue
		}
		for _, k := range sortedKeys(vals) {
			if publicPrefix(k) && strings.Contains(vals[k], "://") {
				baked = append(baked, f+" sets "+k+"="+vals[k])
			}
		}
	}
	if len(baked) > 0 {
		rs = append(rs, warn("build-env", "Build-time values are baked into the image, so staging and production get the same ones: "+strings.Join(baked, "; ")+".",
			"Call your API with a same-origin path like /api and route it with a path route, or load the value at runtime."))
	}

	if o.EnvFile == "" {
		rs = append(rs, warn("env-file", "No env file given, so the container ran with only PORT set.",
			"Create staging.env with the variables the app needs (keep it out of git) and pass --env-file staging.env."))
	}
	return rs
}

func publicPrefix(k string) bool {
	for _, p := range []string{"VITE_", "NEXT_PUBLIC_", "REACT_APP_", "NUXT_PUBLIC_", "PUBLIC_", "EXPO_PUBLIC_"} {
		if strings.HasPrefix(k, p) {
			return true
		}
	}
	return false
}

func sortedKeys(m map[string]string) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func short(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
