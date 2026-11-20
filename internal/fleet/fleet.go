// Package fleet loads state from every known server in parallel and
// resolves apps by name or by the git repo you're standing in.
package fleet

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"scarlet/internal/config"
	"scarlet/internal/gh"
	"scarlet/internal/vps"
)

type Server struct {
	Name   string
	Server config.Server
}

// State is one server's overview (or the error reaching it).
type State struct {
	Server
	Overview *vps.Overview
	Err      error
}

// Servers returns the server named by flag (nickname or user@host),
// or every known server when flag is empty.
func Servers(flag string) ([]Server, error) {
	g, err := config.LoadGlobal()
	if err != nil {
		return nil, err
	}
	if flag != "" {
		if s, ok := g.Servers[flag]; ok {
			return []Server{{flag, s}}, nil
		}
		s, err := config.ParseServer(flag)
		if err != nil {
			return nil, err
		}
		name := s.Host
		if n, ok := g.NameFor(s); ok {
			name = n
		}
		return []Server{{name, s}}, nil
	}
	if len(g.Servers) == 0 {
		return nil, errors.New("no servers yet. Add one with `scarlet server add user@host`, or run `scarlet init` in a repo")
	}
	var out []Server
	for _, n := range g.ServerNames() {
		out = append(out, Server{n, g.Servers[n]})
	}
	return out, nil
}

// Load fetches every server's overview concurrently.
func Load(ctx context.Context, servers []Server, o vps.OverviewOpts) []State {
	states := make([]State, len(servers))
	var wg sync.WaitGroup
	for i, s := range servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			ov, err := vps.LoadOverview(c, s.Name, s.Server, o)
			states[i] = State{Server: s, Overview: ov, Err: err}
		}()
	}
	wg.Wait()
	return states
}

// Resolve finds an app by name, or (name empty) by the current repo.
func Resolve(ctx context.Context, serverFlag, name string) (*config.App, error) {
	servers, err := Servers(serverFlag)
	if err != nil {
		return nil, err
	}
	states := Load(ctx, servers, vps.OverviewOpts{})
	var matches []*config.App
	repo := ""
	if name == "" {
		if repo = gh.LocalRepo(); repo == "" {
			return nil, errors.New("pass an app name (or run this inside a repo set up with `scarlet init`)")
		}
		matches = ForRepo(states, repo)
	} else {
		for _, st := range states {
			if st.Overview != nil {
				if a := st.Overview.App(name); a != nil {
					matches = append(matches, a)
				}
			}
		}
	}
	return pick(matches, servers, states, name, repo)
}

// ForRepo returns apps deployed from repo across all states.
func ForRepo(states []State, repo string) []*config.App {
	var out []*config.App
	for _, st := range states {
		if st.Overview == nil {
			continue
		}
		for _, a := range st.Overview.Apps {
			if strings.EqualFold(a.Repo, repo) {
				out = append(out, a)
			}
		}
	}
	return out
}

func names(ss []Server) string {
	var n []string
	for _, s := range ss {
		n = append(n, s.Name)
	}
	return strings.Join(n, ", ")
}

func unreachable(states []State) string {
	var n []string
	for _, st := range states {
		if st.Err != nil {
			n = append(n, st.Name)
		}
	}
	return strings.Join(n, ", ")
}

// ResolveArgs handles commands shaped `[app] <args...>`: if args[0] names an
// app on a known server it's taken as the app, otherwise the app is inferred
// from the current repo and all args are returned as rest.
func ResolveArgs(ctx context.Context, serverFlag string, args []string) (*config.App, []string, error) {
	servers, err := Servers(serverFlag)
	if err != nil {
		return nil, nil, err
	}
	states := Load(ctx, servers, vps.OverviewOpts{})
	if len(args) > 0 {
		var matches []*config.App
		for _, st := range states {
			if st.Overview != nil {
				if a := st.Overview.App(args[0]); a != nil {
					matches = append(matches, a)
				}
			}
		}
		if len(matches) > 0 {
			a, err := pick(matches, servers, states, args[0], "")
			return a, args[1:], err
		}
	}
	repo := gh.LocalRepo()
	if repo == "" {
		hint := "pass an app name first"
		if len(args) > 0 {
			hint = fmt.Sprintf("no app named %q on %s; pass an app name first", args[0], names(servers))
			if bad := unreachable(states); bad != "" {
				hint += " (unreachable: " + bad + ")"
			}
		}
		return nil, nil, errors.New(hint + " (or run this inside a repo set up with `scarlet init`)")
	}
	a, err := pick(ForRepo(states, repo), servers, states, "", repo)
	return a, args, err
}

func pick(matches []*config.App, servers []Server, states []State, name, repo string) (*config.App, error) {
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		what := fmt.Sprintf("app %q", name)
		if name == "" {
			what = "an app for " + repo
		}
		msg := fmt.Sprintf("couldn't find %s on %s", what, names(servers))
		if bad := unreachable(states); bad != "" {
			msg += " (unreachable: " + bad + ")"
		}
		return nil, errors.New(msg)
	}
	var where []string
	for _, a := range matches {
		where = append(where, a.Name+" on "+a.ServerName)
	}
	return nil, fmt.Errorf("ambiguous: %s. Pick one with --server", strings.Join(where, ", "))
}
