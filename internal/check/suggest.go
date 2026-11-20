package check

import (
	"os"
	"path"
	"path/filepath"
)

// SuggestVolumes proposes volumes for SQLite databases the env file points
// at, e.g. DATABASE_URL=file:/app/data/app.db suggests data:/app/data.
func SuggestVolumes(envFile string) []string {
	env, err := readEnvFile(envFile)
	if err != nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, k := range sortedKeys(env) {
		p := dbPath(env[k])
		if p == "" || p[0] != '/' {
			continue
		}
		dir := path.Dir(path.Clean(p))
		if dir == "/" || seen[dir] {
			continue
		}
		seen[dir] = true
		name := "data"
		if len(out) > 0 {
			name = "data" + string(rune('1'+len(out)))
		}
		out = append(out, name+":"+dir)
	}
	return out
}

// SuggestRelease proposes a release command for the migrations in root.
func SuggestRelease(root string) string {
	for _, t := range migrationTools {
		if _, err := os.Stat(filepath.Join(root, t.marker)); err == nil {
			return t.release
		}
	}
	return ""
}
