// Package cli wires up scarlet's commands.
package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/huh"
	"github.com/charmbracelet/lipgloss"
	"github.com/spf13/cobra"

	"scarlet/internal/config"
	"scarlet/internal/gh"
	"scarlet/internal/initflow"
	"scarlet/internal/tui"
	"scarlet/internal/vps"
)

var Version = "dev"

var (
	sOK   = lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
	sErr  = lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
	sDim  = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	sHead = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("204"))
	sSHA  = lipgloss.NewStyle().Foreground(lipgloss.Color("11"))
)

func Execute() {
	root := &cobra.Command{
		Use:   "scarlet",
		Short: "Build every commit, deploy any of them to your VPS",
		Long: `scarlet builds a Docker image for every commit on your main branch (GitHub
Actions → GHCR) and lets you point staging or production at any commit.

Run it with no arguments inside a repo to open the dashboard.`,
		Version:       Version,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			app, err := config.LoadApp()
			if errors.Is(err, config.ErrNotFound) {
				fmt.Println(sDim.Render("No scarlet.yaml here. Run `scarlet init` to set this repo up, or `scarlet apps` to see what's running."))
				return nil
			} else if err != nil {
				return err
			}
			return tui.Run(app)
		},
	}

	root.AddCommand(
		&cobra.Command{
			Use:   "init",
			Short: "Set up build + deploy for this repo (interactive)",
			RunE:  func(*cobra.Command, []string) error { return initflow.Run() },
		},
		appsCmd(), statusCmd(), deployCmd(), promoteCmd(), redeployCmd(), rollbackCmd(),
		logsCmd(), envCmd(), serverCmd(),
	)

	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, sErr.Render("✗ ")+err.Error())
		os.Exit(1)
	}
}

func ctx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 5*time.Minute)
}

// ---- apps ----

func appsCmd() *cobra.Command {
	var server string
	var all, noStats bool
	c := &cobra.Command{
		Use:     "apps",
		Aliases: []string{"ls", "ps"},
		Short:   "List everything scarlet runs on your server(s)",
		RunE: func(*cobra.Command, []string) error {
			servers, err := resolveServers(server)
			if err != nil {
				return err
			}
			for i, s := range servers {
				if i > 0 {
					fmt.Println()
				}
				fmt.Println(sHead.Render(s.name) + sDim.Render("  "+s.server.String()))
				c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				cs, others, err := vps.Status(c, s.server, vps.StatusOpts{Stats: !noStats, All: all})
				cancel()
				if err != nil {
					fmt.Println(sErr.Render(" " + err.Error()))
					continue
				}
				fmt.Print(tui.AppsTable(cs, others, !noStats))
			}
			return nil
		},
	}
	c.Flags().StringVarP(&server, "server", "s", "", "server nickname or user@host (default: this repo's server, else all known)")
	c.Flags().BoolVarP(&all, "all", "a", false, "also show containers not managed by scarlet")
	c.Flags().BoolVar(&noStats, "no-stats", false, "skip CPU/memory (faster)")
	return c
}

type namedServer struct {
	name   string
	server config.Server
}

func resolveServers(flag string) ([]namedServer, error) {
	g, _ := config.LoadGlobal()
	if flag != "" {
		if s, ok := g.Servers[flag]; ok {
			return []namedServer{{flag, s}}, nil
		}
		return []namedServer{{flag, parseServer(flag)}}, nil
	}
	if app, err := config.LoadApp(); err == nil {
		return []namedServer{{app.Server.Host, app.Server}}, nil
	}
	if len(g.Servers) == 0 {
		return nil, errors.New("no known servers yet. Run `scarlet init` in a repo, or pass --server user@host")
	}
	var out []namedServer
	for _, n := range g.ServerNames() {
		out = append(out, namedServer{n, g.Servers[n]})
	}
	return out, nil
}

func parseServer(s string) config.Server {
	var srv config.Server
	if u, h, ok := strings.Cut(s, "@"); ok {
		srv.User, s = u, h
	}
	if h, p, ok := strings.Cut(s, ":"); ok {
		srv.Port, _ = strconv.Atoi(p)
		s = h
	}
	srv.Host = s
	return srv
}

// ---- status ----

func statusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show what's deployed for this app, plus recent deploys",
		RunE: func(*cobra.Command, []string) error {
			app, err := config.LoadApp()
			if err != nil {
				return err
			}
			c, cancel := ctx()
			defer cancel()
			cur, err := vps.Current(c, app)
			if err != nil {
				return err
			}
			fmt.Println(sHead.Render(app.Name) + sDim.Render("  "+app.Server.String()))
			for _, env := range app.EnvNames() {
				if k, ok := cur[env]; ok {
					fmt.Printf(" %-12s %s  %s  %s\n", env, sSHA.Render(gh.Short(k.SHA)), k.Status,
						sDim.Render("deployed "+k.DeployedAt.Local().Format("Jan 2 15:04")+" by "+k.DeployedBy))
				} else {
					fmt.Printf(" %-12s %s\n", env, sDim.Render("not deployed"))
				}
			}
			hist, err := vps.History(c, app, "")
			if err == nil && len(hist) > 0 {
				fmt.Println("\n" + sDim.Render(" recent deploys"))
				for i, h := range hist {
					if i == 10 {
						break
					}
					fmt.Printf(" %s  %-12s %s  %s\n", sDim.Render(h.At.Local().Format("Jan 2 15:04")), h.Env,
						sSHA.Render(gh.Short(h.SHA)), sDim.Render(h.DeployedBy))
				}
			}
			return nil
		},
	}
}

// ---- deploy / promote / redeploy / rollback ----

func deployCmd() *cobra.Command {
	var yes bool
	c := &cobra.Command{
		Use:   "deploy <env> [commit]",
		Short: "Deploy a commit (default: newest successful build) to an environment",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(_ *cobra.Command, args []string) error {
			app, err := config.LoadApp()
			if err != nil {
				return err
			}
			var sha string
			if len(args) == 2 {
				if sha, err = gh.ResolveSHA(app.Repo, args[1]); err != nil {
					return err
				}
			} else {
				latest, err := gh.LatestBuilt(app.Repo, app.Branch)
				if err != nil {
					return err
				}
				sha = latest.SHA
				fmt.Println(sDim.Render("Newest build: ") + sSHA.Render(latest.Short()) + " " + latest.Message)
			}
			return doDeploy(app, args[0], sha, yes)
		},
	}
	c.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask for confirmation")
	return c
}

func promoteCmd() *cobra.Command {
	var yes bool
	var from, to string
	c := &cobra.Command{
		Use:   "promote",
		Short: "Deploy whatever is on staging to production",
		RunE: func(*cobra.Command, []string) error {
			app, err := config.LoadApp()
			if err != nil {
				return err
			}
			c, cancel := ctx()
			cur, err := vps.Current(c, app)
			cancel()
			if err != nil {
				return err
			}
			src, ok := cur[from]
			if !ok {
				return fmt.Errorf("nothing deployed on %s", from)
			}
			return doDeploy(app, to, src.SHA, yes)
		},
	}
	c.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask for confirmation")
	c.Flags().StringVar(&from, "from", config.Staging, "source environment")
	c.Flags().StringVar(&to, "to", config.Production, "target environment")
	return c
}

func redeployCmd() *cobra.Command {
	var yes bool
	c := &cobra.Command{
		Use:   "redeploy <env>",
		Short: "Recreate the running container (same commit, picks up env changes)",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			app, err := config.LoadApp()
			if err != nil {
				return err
			}
			c, cancel := ctx()
			cur, err := vps.Current(c, app)
			cancel()
			if err != nil {
				return err
			}
			k, ok := cur[args[0]]
			if !ok {
				return fmt.Errorf("nothing deployed on %s yet", args[0])
			}
			return doDeploy(app, args[0], k.SHA, yes)
		},
	}
	c.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask for confirmation")
	return c
}

func rollbackCmd() *cobra.Command {
	var yes bool
	c := &cobra.Command{
		Use:   "rollback <env>",
		Short: "Go back to the previously deployed commit",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			app, err := config.LoadApp()
			if err != nil {
				return err
			}
			env := args[0]
			c, cancel := ctx()
			cur, err := vps.Current(c, app)
			if err != nil {
				cancel()
				return err
			}
			hist, err := vps.History(c, app, env)
			cancel()
			if err != nil {
				return err
			}
			now := cur[env].SHA
			for _, h := range hist {
				if h.SHA != now {
					fmt.Println(sDim.Render("Previous deploy: ") + sSHA.Render(gh.Short(h.SHA)) +
						sDim.Render(" ("+h.At.Local().Format("Jan 2 15:04")+")"))
					return doDeploy(app, env, h.SHA, yes)
				}
			}
			return fmt.Errorf("no earlier deploy of %s to roll back to", env)
		},
	}
	c.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask for confirmation")
	return c
}

func doDeploy(app *config.App, env, sha string, yes bool) error {
	if _, err := app.Env(env); err != nil {
		return err
	}
	if !yes && env == config.Production {
		ok := false
		err := huh.NewConfirm().Title(fmt.Sprintf("Deploy %s to production?", gh.Short(sha))).Value(&ok).Run()
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
	}
	fmt.Println(sHead.Render("Deploying ") + sSHA.Render(gh.Short(sha)) + sHead.Render(" → "+env))
	c, cancel := ctx()
	defer cancel()
	err := vps.Deploy(c, app, env, sha, os.Stdout)
	if errors.Is(err, vps.ErrImageMissing) {
		return fmt.Errorf("no image for %s in GHCR. Rebuild it with: gh workflow run %s -f sha=%s", gh.Short(sha), gh.Workflow, sha)
	}
	if err != nil {
		return err
	}
	fmt.Println(sOK.Render("✓ ") + env + " is on " + gh.Short(sha))
	return nil
}

// ---- logs ----

func logsCmd() *cobra.Command {
	var follow bool
	var tail int
	c := &cobra.Command{
		Use:   "logs <env>",
		Short: "Show container logs",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			app, err := config.LoadApp()
			if err != nil {
				return err
			}
			if _, err := app.Env(args[0]); err != nil {
				return err
			}
			return vps.Logs(app, args[0], tail, follow)
		},
	}
	c.Flags().BoolVarP(&follow, "follow", "f", false, "stream new log lines")
	c.Flags().IntVarP(&tail, "tail", "n", 100, "number of lines")
	return c
}

// ---- env ----

func envCmd() *cobra.Command {
	c := &cobra.Command{Use: "env", Short: "Manage environment variables stored on the server"}
	push := &cobra.Command{
		Use:   "push <env> <file>",
		Short: "Upload a .env file (replaces the current one), then redeploy to apply",
		Args:  cobra.ExactArgs(2),
		RunE: func(_ *cobra.Command, args []string) error {
			app, err := config.LoadApp()
			if err != nil {
				return err
			}
			if _, err := app.Env(args[0]); err != nil {
				return err
			}
			b, err := os.ReadFile(args[1])
			if err != nil {
				return err
			}
			c, cancel := ctx()
			defer cancel()
			if err := vps.PushEnv(c, app, args[0], b); err != nil {
				return err
			}
			fmt.Println(sOK.Render("✓ ") + "Uploaded. Apply with: scarlet redeploy " + args[0])
			return nil
		},
	}
	pull := &cobra.Command{
		Use:   "pull <env>",
		Short: "Print the server's .env for an environment",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			app, err := config.LoadApp()
			if err != nil {
				return err
			}
			c, cancel := ctx()
			defer cancel()
			out, err := vps.PullEnv(c, app, args[0])
			if err != nil {
				return err
			}
			fmt.Print(out)
			return nil
		},
	}
	c.AddCommand(push, pull)
	return c
}

// ---- server ----

func serverCmd() *cobra.Command {
	c := &cobra.Command{Use: "server", Short: "Manage servers"}
	var email string
	setup := &cobra.Command{
		Use:   "setup [nickname|user@host]",
		Short: "Install/repair Docker, Caddy and scarlet's directories on a server",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			flag := ""
			if len(args) == 1 {
				flag = args[0]
			}
			servers, err := resolveServers(flag)
			if err != nil {
				return err
			}
			if len(servers) != 1 {
				return errors.New("several known servers; pass one: scarlet server setup <nickname>")
			}
			return vps.Setup(servers[0].server, email)
		},
	}
	setup.Flags().StringVar(&email, "email", "", "email for Let's Encrypt")
	list := &cobra.Command{
		Use:   "list",
		Short: "List known servers",
		RunE: func(*cobra.Command, []string) error {
			g, err := config.LoadGlobal()
			if err != nil {
				return err
			}
			for _, n := range g.ServerNames() {
				fmt.Printf(" %-20s %s\n", n, sDim.Render(g.Servers[n].String()))
			}
			return nil
		},
	}
	c.AddCommand(setup, list)
	return c
}
