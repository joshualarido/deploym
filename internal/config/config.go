// Package config defines an app's deploy config (stored on the server at
// /opt/scarlet/apps/<app>/app.yaml) and the per-user list of known servers
// (~/.config/scarlet/servers.yaml).
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Standard environment names. Staging is always listed first.
const (
	Staging    = "staging"
	Production = "production"
)

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,40}$`)

// ValidName reports whether s is usable as an app or environment name
// (it ends up in container names, file paths and Docker labels).
func ValidName(s string) bool { return nameRe.MatchString(s) }

type Server struct {
	Host string `yaml:"host"`
	User string `yaml:"user"`
	Port int    `yaml:"port,omitempty"`
}

// Target is the ssh destination, e.g. deploy@1.2.3.4.
func (s Server) Target() string {
	if s.User == "" {
		return s.Host
	}
	return s.User + "@" + s.Host
}

func (s Server) String() string {
	if s.Port != 0 && s.Port != 22 {
		return s.Target() + ":" + strconv.Itoa(s.Port)
	}
	return s.Target()
}

// ParseServer parses user@host[:port].
func ParseServer(s string) (Server, error) {
	var srv Server
	if u, h, ok := strings.Cut(s, "@"); ok {
		srv.User, s = u, h
	}
	if h, p, ok := strings.Cut(s, ":"); ok {
		n, err := strconv.Atoi(p)
		if err != nil {
			return srv, fmt.Errorf("bad port in %q", s)
		}
		srv.Port, s = n, h
	}
	if srv.Port == 22 {
		srv.Port = 0
	}
	srv.Host = s
	if srv.Host == "" {
		return srv, errors.New("missing host")
	}
	return srv, nil
}

type Environment struct {
	// Domain routed through Caddy (automatic HTTPS). Enables zero-downtime deploys.
	Domain string `yaml:"domain,omitempty"`
	// Path, when set, routes only Domain/Path/* to this app (e.g. "/api"), so
	// several apps can share one domain. Empty means the whole domain.
	Path string `yaml:"path,omitempty"`
	// Paths, when set, routes multiple path prefixes on Domain to this app
	// (e.g. ["/api", "/.well-known"]). Mutually exclusive with Path.
	Paths []string `yaml:"paths,omitempty"`
	// StripPath removes the matched path prefix before forwarding, so the app
	// sees /users instead of /api/users.
	StripPath bool `yaml:"strip_path,omitempty"`
	// HostPort publishes the container directly on the VPS when no domain is set.
	HostPort int `yaml:"host_port,omitempty"`
}

// RoutePaths returns the path prefixes routed to this environment on Domain
// (e.g. ["/api", "/.well-known"], ["/api"], or ["/"] for the whole domain).
// Returns nil when Domain is empty.
func (e Environment) RoutePaths() []string {
	if e.Domain == "" {
		return nil
	}
	if len(e.Paths) > 0 {
		out := make([]string, len(e.Paths))
		copy(out, e.Paths)
		return out
	}
	if e.Path != "" {
		return []string{e.Path}
	}
	return []string{"/"}
}

// URL is where the environment is reachable.
func (e Environment) URL(host string) string {
	if e.Domain != "" {
		switch len(e.Paths) {
		case 0:
			return "https://" + e.Domain + e.Path
		case 1:
			if e.Paths[0] == "/" {
				return "https://" + e.Domain
			}
			return "https://" + e.Domain + e.Paths[0]
		default:
			return "https://" + e.Domain + " (" + strings.Join(e.Paths, ", ") + ")"
		}
	}
	return fmt.Sprintf("http://%s:%d", host, e.HostPort)
}

// Volume is a named Docker volume mounted into the app's containers. Each
// environment gets its own copy, so staging never touches production data.
type Volume struct {
	Name string
	Path string
}

// ParseVolume parses "name:/path/in/container".
func ParseVolume(s string) (Volume, error) {
	n, p, ok := strings.Cut(strings.TrimSpace(s), ":")
	v := Volume{Name: n, Path: p}
	if !ok || !ValidName(n) {
		return v, fmt.Errorf("volume %q must look like name:/path (lowercase name, absolute path)", s)
	}
	if !strings.HasPrefix(p, "/") || strings.ContainsAny(p, ": \t\n") || p == "/" {
		return v, fmt.Errorf("volume %q: the path must be an absolute directory inside the container", s)
	}
	return v, nil
}

func (v Volume) String() string { return v.Name + ":" + v.Path }

var pathRe = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)+$`)

// ValidPath reports whether p can be a route prefix like /api or /v1/admin.
func ValidPath(p string) bool { return pathRe.MatchString(p) }

type App struct {
	Name        string `yaml:"app"`
	Repo        string `yaml:"repo"`
	Branch      string `yaml:"branch"`
	Image       string `yaml:"image"`
	Dockerfile  string `yaml:"dockerfile"`
	Context     string `yaml:"context"`
	Platform    string `yaml:"platform,omitempty"`
	Port        int    `yaml:"port"`
	Healthcheck string `yaml:"healthcheck"`
	// Volumes are mounted into every container of the app, as name:/path.
	Volumes []string `yaml:"volumes,omitempty"`
	// Release runs once per deploy in a one-off container of the new image
	// (same env file and volumes), before it receives traffic. A failure
	// aborts the deploy. Typical use: database migrations.
	Release      string                 `yaml:"release,omitempty"`
	Retention    int                    `yaml:"retention"`
	Environments map[string]Environment `yaml:"environments"`

	// Server the app lives on (not serialized: it's wherever app.yaml is).
	Server     Server `yaml:"-"`
	ServerName string `yaml:"-"`
}

// EnvNames returns environment names with staging and production first.
func (a *App) EnvNames() []string {
	rank := func(n string) int {
		switch n {
		case Staging:
			return 0
		case Production:
			return 1
		}
		return 2
	}
	names := make([]string, 0, len(a.Environments))
	for n := range a.Environments {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		if rank(names[i]) != rank(names[j]) {
			return rank(names[i]) < rank(names[j])
		}
		return names[i] < names[j]
	})
	return names
}

func (a *App) Env(name string) (Environment, error) {
	e, ok := a.Environments[name]
	if !ok {
		return e, fmt.Errorf("%s has no environment %q (has: %s)", a.Name, name, strings.Join(a.EnvNames(), ", "))
	}
	return e, nil
}

func (a *App) Validate() error {
	switch {
	case !ValidName(a.Name):
		return fmt.Errorf("app name %q must be lowercase letters, digits and dashes", a.Name)
	case a.Repo == "":
		return errors.New("repo is required (owner/name)")
	case a.Image == "":
		return errors.New("image is required")
	case a.Port <= 0:
		return errors.New("port must be the port your container listens on")
	case len(a.Environments) == 0:
		return errors.New("at least one environment is required")
	}
	if strings.ContainsAny(a.Release, "\n\r") {
		return errors.New("release must be a single line (chain commands with &&)")
	}
	seen := map[string]bool{}
	for _, raw := range a.Volumes {
		v, err := ParseVolume(raw)
		if err != nil {
			return err
		}
		if seen[v.Name] {
			return fmt.Errorf("volume name %q is used twice", v.Name)
		}
		seen[v.Name] = true
	}
	for n, e := range a.Environments {
		if !ValidName(n) {
			return fmt.Errorf("environment name %q is invalid", n)
		}
		if e.Domain == "" && e.HostPort == 0 {
			return fmt.Errorf("environment %q needs a domain or a host_port", n)
		}
		if e.Path != "" && len(e.Paths) > 0 {
			return fmt.Errorf("environment %q: set either path or paths, not both", n)
		}
		if e.Path != "" && e.Domain == "" {
			return fmt.Errorf("environment %q has a path but no domain", n)
		}
		if len(e.Paths) > 0 && e.Domain == "" {
			return fmt.Errorf("environment %q has paths but no domain", n)
		}
		if e.Path != "" && !ValidPath(e.Path) {
			return fmt.Errorf("environment %q: path %q must look like /api (no trailing slash)", n, e.Path)
		}
		seenPaths := map[string]bool{}
		for _, p := range e.Paths {
			if p != "/" && !ValidPath(p) {
				return fmt.Errorf("environment %q: path %q must look like /api (no trailing slash)", n, p)
			}
			if seenPaths[p] {
				return fmt.Errorf("environment %q: duplicate path %q", n, p)
			}
			seenPaths[p] = true
			if p == "/" && e.StripPath {
				return fmt.Errorf("environment %q: strip_path cannot be used with root path \"/\"", n)
			}
		}
	}
	return nil
}

// ParsedVolumes returns the app's volumes. Call Validate first.
func (a *App) ParsedVolumes() []Volume {
	vs := make([]Volume, 0, len(a.Volumes))
	for _, raw := range a.Volumes {
		if v, err := ParseVolume(raw); err == nil {
			vs = append(vs, v)
		}
	}
	return vs
}

func (a *App) ApplyDefaults() {
	if a.Branch == "" {
		a.Branch = "main"
	}
	if a.Dockerfile == "" {
		a.Dockerfile = "Dockerfile"
	}
	if a.Context == "" {
		a.Context = "."
	}
	if a.Retention == 0 {
		a.Retention = 20
	}
}

// ParseApp decodes an app.yaml.
func ParseApp(b []byte) (*App, error) {
	var a App
	if err := yaml.Unmarshal(b, &a); err != nil {
		return nil, err
	}
	a.ApplyDefaults()
	return &a, a.Validate()
}

// Marshal encodes the app as app.yaml.
func (a *App) Marshal() ([]byte, error) {
	a.ApplyDefaults()
	b, err := yaml.Marshal(a)
	if err != nil {
		return nil, err
	}
	header := "# Managed by scarlet (`scarlet init` in the repo writes this).\n"
	return append([]byte(header), b...), nil
}

// ---- per-user known servers ----

type Global struct {
	Servers map[string]Server `yaml:"servers"`
}

func globalPath() (string, error) {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "scarlet", "servers.yaml"), nil
}

func LoadGlobal() (*Global, error) {
	g := &Global{Servers: map[string]Server{}}
	p, err := globalPath()
	if err != nil {
		return g, err
	}
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return g, nil
	} else if err != nil {
		return g, err
	}
	if err := yaml.Unmarshal(b, g); err != nil {
		return g, fmt.Errorf("%s: %w", p, err)
	}
	if g.Servers == nil {
		g.Servers = map[string]Server{}
	}
	return g, nil
}

// ServerNames returns known server names sorted.
func (g *Global) ServerNames() []string {
	names := make([]string, 0, len(g.Servers))
	for n := range g.Servers {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// NameFor returns the nickname of s if it's known.
func (g *Global) NameFor(s Server) (string, bool) {
	for n, k := range g.Servers {
		if k == s {
			return n, true
		}
	}
	return "", false
}

// Remember stores a server under name (defaults to its host) and saves.
func (g *Global) Remember(name string, s Server) error {
	if name == "" {
		name = s.Host
	}
	if old, ok := g.NameFor(s); ok && old != name {
		delete(g.Servers, old)
	}
	g.Servers[name] = s
	return g.save()
}

func (g *Global) Forget(name string) error {
	if _, ok := g.Servers[name]; !ok {
		return fmt.Errorf("no server named %q", name)
	}
	delete(g.Servers, name)
	return g.save()
}

func (g *Global) save() error {
	p, err := globalPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	b, err := yaml.Marshal(g)
	if err != nil {
		return err
	}
	return os.WriteFile(p, b, 0o600)
}
