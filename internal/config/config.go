// Package config handles the per-repo scarlet.yaml and the global list of
// known servers (~/.config/scarlet/servers.yaml).
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"

	"gopkg.in/yaml.v3"
)

const FileName = "scarlet.yaml"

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

type Environment struct {
	// Domain routed through Caddy (automatic HTTPS). Enables zero-downtime deploys.
	Domain string `yaml:"domain,omitempty"`
	// HostPort publishes the container directly on the VPS when no domain is set.
	HostPort int `yaml:"host_port,omitempty"`
}

type App struct {
	Name         string                 `yaml:"app"`
	Repo         string                 `yaml:"repo"`
	Branch       string                 `yaml:"branch"`
	Image        string                 `yaml:"image"`
	Dockerfile   string                 `yaml:"dockerfile"`
	Context      string                 `yaml:"context"`
	Platform     string                 `yaml:"platform,omitempty"`
	Port         int                    `yaml:"port"`
	Healthcheck  string                 `yaml:"healthcheck"`
	Retention    int                    `yaml:"retention"`
	Server       Server                 `yaml:"server"`
	Environments map[string]Environment `yaml:"environments"`

	// Dir is the directory containing scarlet.yaml (not serialized).
	Dir string `yaml:"-"`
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
		return e, fmt.Errorf("unknown environment %q (have: %v)", name, a.EnvNames())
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
	case a.Server.Host == "":
		return errors.New("server.host is required")
	case a.Port <= 0:
		return errors.New("port must be the port your container listens on")
	case len(a.Environments) == 0:
		return errors.New("at least one environment is required")
	}
	for n, e := range a.Environments {
		if !ValidName(n) {
			return fmt.Errorf("environment name %q is invalid", n)
		}
		if e.Domain == "" && e.HostPort == 0 {
			return fmt.Errorf("environment %q needs a domain or a host_port", n)
		}
	}
	return nil
}

func (a *App) applyDefaults() {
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

// Find walks up from dir looking for scarlet.yaml.
func Find(dir string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	for {
		p := filepath.Join(dir, FileName)
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", ErrNotFound
		}
		dir = parent
	}
}

var ErrNotFound = errors.New("no scarlet.yaml found (run `scarlet init` in your repo)")

// LoadApp finds and parses scarlet.yaml starting at the current directory.
func LoadApp() (*App, error) {
	p, err := Find(".")
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	var a App
	if err := yaml.Unmarshal(b, &a); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	a.applyDefaults()
	a.Dir = filepath.Dir(p)
	if err := a.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	return &a, nil
}

func (a *App) Save(path string) error {
	a.applyDefaults()
	b, err := yaml.Marshal(a)
	if err != nil {
		return err
	}
	header := "# scarlet deploy config. Commit this file.\n# Docs: run `scarlet --help`\n"
	return os.WriteFile(path, append([]byte(header), b...), 0o644)
}

// ---- global known servers ----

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

// Remember stores a server under name (defaults to its host) and saves.
func (g *Global) Remember(name string, s Server) error {
	if name == "" {
		name = s.Host
	}
	g.Servers[name] = s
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
