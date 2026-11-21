// Package cli wires up scarlet's commands.
package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/huh"
	"github.com/charmbracelet/lipgloss"
	"github.com/spf13/cobra"

	"scarlet/internal/config"
	"scarlet/internal/editor"
	"scarlet/internal/fleet"
	"scarlet/internal/gh"
	"scarlet/internal/initflow"
	"scarlet/internal/tui"
	"scarlet/internal/update"
	"scarlet/internal/vps"
)

var Version = "dev"

var (
	sOK   = lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
	sErr  = lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
	sWarn = lipgloss.NewStyle().Foreground(lipgloss.Color("11"))
	sDim  = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	sHead = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("204"))
)

// serverFlag is the global --server/-s (nickname or user@host).
var serverFlag string

func Execute() {
	root := &cobra.Command{
		Use:   "scarlet",
		Short: "Build every commit, deploy any of them to your VPS",
		Long: `scarlet builds a Docker image for every commit on main (GitHub Actions → GHCR)
and lets you point staging or production at any commit, on any of your servers.

  scarlet               dashboard: servers → apps → commit history (works anywhere)
  scarlet init          set up a project (run inside its repo)
  scarlet check         build and run the image like a deploy, report what would break
  scarlet server add    add a server you (or a teammate) already set up
  scarlet doctor        check this machine and your servers, with fixes

Commands that act on an app take its name first, e.g. ` + "`scarlet deploy api staging`" + `.
Inside a repo set up with scarlet, the name can be left out.`,
		Version:       Version,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			servers, err := fleet.Servers(serverFlag)
			if err != nil {
				fmt.Println(sDim.Render("No servers yet. Add one with ") + "scarlet server add user@host" +
					sDim.Render(", or run ") + "scarlet init" + sDim.Render(" inside a project."))
				return nil
			}
			return tui.Run(servers, gh.LocalRepo())
		},
	}
	root.PersistentFlags().StringVarP(&serverFlag, "server", "s", "", "server nickname or user@host (default: all known servers)")

	root.AddCommand(
		&cobra.Command{
			Use:   "init",
			Short: "Set up build + deploy for the repo you're in (interactive)",
			RunE:  func(*cobra.Command, []string) error { return initflow.Run() },
		},
		appsCmd(), statusCmd(), deployCmd(), promoteCmd(), redeployCmd(), rollbackCmd(), stopCmd(), startCmd(),
		logsCmd(), envCmd(), removeCmd(), serverCmd(), updateCmd(), doctorCmd(), checkCmd(), skillCmd(),
	)
	update.Cleanup()

	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, sErr.Render("✗ ")+err.Error())
		os.Exit(1)
	}
}

func ctx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 5*time.Minute)
}

// resolve parses `[app] <want...>` and checks the remaining arg count.
func resolve(args []string, min, max int, usage string) (*config.App, []string, error) {
	c, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	app, rest, err := fleet.ResolveArgs(c, serverFlag, args)
	if err != nil {
		return nil, nil, err
	}
	if len(rest) < min || len(rest) > max {
		return nil, nil, fmt.Errorf("usage: scarlet %s", usage)
	}
	return app, rest, nil
}

// ---- apps ----

func appsCmd() *cobra.Command {
	var all, noStats bool
	c := &cobra.Command{
		Use:     "apps",
		Aliases: []string{"ls", "ps"},
		Short:   "List every app on every server, with what's deployed",
		RunE: func(*cobra.Command, []string) error {
			servers, err := fleet.Servers(serverFlag)
			if err != nil {
				return err
			}
			states := fleet.Load(context.Background(), servers, vps.OverviewOpts{Stats: !noStats, All: all})
			for i, st := range states {
				if i > 0 {
					fmt.Println()
				}
				hdr := sHead.Render(st.Name) + sDim.Render("  "+st.Server.Server.String())
				if st.Err == nil && st.Overview != nil {
					if health := tui.HostHealthCompact(st.Overview.Host); health != "" {
						hdr += "   " + health
					}
				}
				fmt.Println(hdr)
				switch {
				case st.Err != nil:
					fmt.Println(sErr.Render(" unreachable: " + st.Err.Error()))
				case st.Overview.NotSetUp:
					fmt.Println(sWarn.Render(" not set up. Run `scarlet server setup " + st.Name + "`"))
				default:
					fmt.Print(tui.AppsTable(st.Overview, all))
					if n := len(st.Overview.Others); n > 0 && !all {
						fmt.Println(sDim.Render(fmt.Sprintf(" + %d other containers (-a to show)", n)))
					}
				}
			}
			return nil
		},
	}
	c.Flags().BoolVarP(&all, "all", "a", false, "also show containers not managed by scarlet")
	c.Flags().BoolVar(&noStats, "no-stats", false, "skip memory usage (faster)")
	return c
}

// ---- status ----

func statusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status [app]",
		Short: "What's deployed for an app, plus recent deploys",
		RunE: func(_ *cobra.Command, args []string) error {
			app, _, err := resolve(args, 0, 0, "status [app]")
			if err != nil {
				return err
			}
			c, cancel := ctx()
			defer cancel()
			cur, err := vps.Current(c, app)
			if err != nil {
				return err
			}
			fmt.Println(sHead.Render(app.Name) + sDim.Render("  "+app.Repo+" · "+app.ServerName))
			for _, env := range app.EnvNames() {
				url := app.Environments[env].URL(app.Server.Host)
				if k, ok := cur[env]; ok {
					msg := k.Message
					if msg == "" {
						msg = "commit " + gh.Short(k.SHA)
					}
					fmt.Printf(" %-12s %s  %s\n", env, msg, sDim.Render(fmt.Sprintf("(%s) %s · by %s · %s · %s",
						gh.Short(k.SHA), k.DeployedAt.Local().Format("Jan 2 15:04"), k.DeployedBy, k.Status, url)))
				} else {
					fmt.Printf(" %-12s %s\n", env, sDim.Render("not deployed · "+url))
				}
			}
			hist, err := vps.History(c, app, "")
			if err == nil && len(hist) > 0 {
				fmt.Println("\n" + sDim.Render(" recent deploys"))
				for i, h := range hist {
					if i == 10 {
						break
					}
					fmt.Printf(" %s  %-12s %s %s\n", sDim.Render(h.At.Local().Format("Jan 2 15:04")), h.Env,
						h.Message, sDim.Render("("+gh.Short(h.SHA)+") by "+h.DeployedBy))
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
		Use:   "deploy [app] <env> [commit]",
		Short: "Deploy a commit (default: newest successful build) to an environment",
		Args:  cobra.RangeArgs(1, 3),
		RunE: func(_ *cobra.Command, args []string) error {
			app, rest, err := resolve(args, 1, 2, "deploy [app] <env> [commit]")
			if err != nil {
				return err
			}
			var commit gh.Commit
			if len(rest) == 2 {
				if commit, err = gh.ResolveCommit(app.Repo, rest[1]); err != nil {
					return err
				}
			} else {
				if commit, err = gh.LatestBuilt(app.Repo, app.Branch); err != nil {
					return err
				}
				fmt.Println(sDim.Render("Newest build: ") + commit.Message + sDim.Render(" ("+commit.Short()+")"))
			}
			return doDeploy(app, rest[0], commit.SHA, commit.Message, yes)
		},
	}
	c.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask for confirmation")
	return c
}

func promoteCmd() *cobra.Command {
	var yes bool
	var from, to string
	c := &cobra.Command{
		Use:   "promote [app]",
		Short: "Deploy whatever is on staging to production",
		RunE: func(_ *cobra.Command, args []string) error {
			app, _, err := resolve(args, 0, 0, "promote [app]")
			if err != nil {
				return err
			}
			src, err := currentOn(app, from)
			if err != nil {
				return err
			}
			return doDeploy(app, to, src.SHA, src.Message, yes)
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
		Use:   "redeploy [app] <env>",
		Short: "Recreate the running container (same commit, picks up env changes)",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(_ *cobra.Command, args []string) error {
			app, rest, err := resolve(args, 1, 1, "redeploy [app] <env>")
			if err != nil {
				return err
			}
			k, err := currentOn(app, rest[0])
			if err != nil {
				return err
			}
			return doDeploy(app, rest[0], k.SHA, k.Message, yes)
		},
	}
	c.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask for confirmation")
	return c
}

func rollbackCmd() *cobra.Command {
	var yes bool
	c := &cobra.Command{
		Use:   "rollback [app] <env>",
		Short: "Go back to the previously deployed commit",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(_ *cobra.Command, args []string) error {
			app, rest, err := resolve(args, 1, 1, "rollback [app] <env>")
			if err != nil {
				return err
			}
			env := rest[0]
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
					fmt.Println(sDim.Render("Previous deploy: ") + h.Message +
						sDim.Render(" ("+gh.Short(h.SHA)+", "+h.At.Local().Format("Jan 2 15:04")+" by "+h.DeployedBy+")"))
					return doDeploy(app, env, h.SHA, h.Message, yes)
				}
			}
			return fmt.Errorf("no earlier deploy of %s to roll back to", env)
		},
	}
	c.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask for confirmation")
	return c
}

func stopCmd() *cobra.Command {
	var yes bool
	c := &cobra.Command{
		Use:   "stop [app] <env>",
		Short: "Stop an environment's container (kept, so `scarlet start` brings it back)",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(_ *cobra.Command, args []string) error {
			app, rest, err := resolve(args, 1, 1, "stop [app] <env>")
			if err != nil {
				return err
			}
			env := rest[0]
			if _, err := app.Env(env); err != nil {
				return err
			}
			if !yes && env == config.Production {
				ok := false
				if err := huh.NewConfirm().Title(fmt.Sprintf("Stop %s/production? It goes offline until you start it.", app.Name)).
					Value(&ok).Run(); err != nil {
					return err
				}
				if !ok {
					return nil
				}
			}
			return setRunning(app, env, false)
		},
	}
	c.Flags().BoolVarP(&yes, "yes", "y", false, "don't ask for confirmation")
	return c
}

func startCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "start [app] <env>",
		Short: "Start a stopped environment again (same commit)",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(_ *cobra.Command, args []string) error {
			app, rest, err := resolve(args, 1, 1, "start [app] <env>")
			if err != nil {
				return err
			}
			return setRunning(app, rest[0], true)
		},
	}
}

func setRunning(app *config.App, env string, running bool) error {
	c, cancel := ctx()
	defer cancel()
	err := vps.SetRunning(c, app, env, running, os.Stdout)
	var busy *vps.BusyError
	if errors.As(err, &busy) {
		return errors.New(strings.TrimPrefix(strings.TrimSpace(busy.Msg), "!! "))
	}
	if err != nil {
		return err
	}
	state := "stopped"
	if running {
		state = "running"
	}
	fmt.Println(sOK.Render("✓ ") + app.Name + "/" + env + " is " + state)
	return nil
}

func currentOn(app *config.App, env string) (vps.Container, error) {
	if _, err := app.Env(env); err != nil {
		return vps.Container{}, err
	}
	c, cancel := ctx()
	defer cancel()
	cur, err := vps.Current(c, app)
	if err != nil {
		return vps.Container{}, err
	}
	k, ok := cur[env]
	if !ok {
		return k, fmt.Errorf("nothing deployed on %s/%s yet", app.Name, env)
	}
	return k, nil
}

func doDeploy(app *config.App, env, sha, message string, yes bool) error {
	if _, err := app.Env(env); err != nil {
		return err
	}
	label := message
	if label == "" {
		label = gh.Short(sha)
	}
	if !yes && env == config.Production {
		ok := false
		title := fmt.Sprintf("Deploy “%s” to %s/production?", label, app.Name)
		if err := huh.NewConfirm().Title(title).Value(&ok).Run(); err != nil {
			return err
		}
		if !ok {
			return nil
		}
	}
	fmt.Println(sHead.Render("Deploying ") + label + sDim.Render(" ("+gh.Short(sha)+")") + sHead.Render(" → "+app.Name+"/"+env))
	c, cancel := ctx()
	defer cancel()
	err := vps.Deploy(c, app, vps.DeployRequest{Env: env, SHA: sha, Message: message, Actor: gh.Actor()}, os.Stdout)
	var busy *vps.BusyError
	switch {
	case errors.Is(err, vps.ErrImageMissing):
		return fmt.Errorf("no image for %s in GHCR. Rebuild it with: gh workflow run %s -R %s -f sha=%s",
			gh.Short(sha), gh.Workflow, app.Repo, sha)
	case errors.As(err, &busy):
		return errors.New(strings.TrimPrefix(strings.TrimSpace(busy.Msg), "!! "))
	case err != nil:
		return err
	}
	fmt.Println(sOK.Render("✓ ") + app.Name + "/" + env + " is now on “" + label + "”")
	return nil
}

// ---- logs ----

func logsCmd() *cobra.Command {
	var follow bool
	var tail int
	c := &cobra.Command{
		Use:   "logs [app] <env>",
		Short: "Show container logs",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(_ *cobra.Command, args []string) error {
			app, rest, err := resolve(args, 1, 1, "logs [app] <env>")
			if err != nil {
				return err
			}
			if _, err := app.Env(rest[0]); err != nil {
				return err
			}
			return vps.Logs(app, rest[0], tail, follow)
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
		Use:   "push [app] <env> <file>",
		Short: "Upload a .env file (replaces the current one), then redeploy to apply",
		Args:  cobra.RangeArgs(2, 3),
		RunE: func(_ *cobra.Command, args []string) error {
			app, rest, err := resolve(args, 2, 2, "env push [app] <env> <file>")
			if err != nil {
				return err
			}
			if _, err := app.Env(rest[0]); err != nil {
				return err
			}
			b, err := os.ReadFile(rest[1])
			if err != nil {
				return err
			}
			c, cancel := ctx()
			defer cancel()
			if err := vps.PushEnv(c, app, rest[0], b); err != nil {
				return err
			}
			fmt.Println(sOK.Render("✓ ") + "Uploaded. Apply with: scarlet redeploy " + app.Name + " " + rest[0])
			return nil
		},
	}
	pull := &cobra.Command{
		Use:   "pull [app] <env>",
		Short: "Print the server's .env for an environment",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(_ *cobra.Command, args []string) error {
			app, rest, err := resolve(args, 1, 1, "env pull [app] <env>")
			if err != nil {
				return err
			}
			c, cancel := ctx()
			defer cancel()
			out, err := vps.PullEnv(c, app, rest[0])
			if err != nil {
				return err
			}
			fmt.Print(out)
			return nil
		},
	}
	var noRedeploy bool
	edit := &cobra.Command{
		Use:   "edit [app] <env>",
		Short: "Edit the server's .env in a built-in editor, then offer to redeploy",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(_ *cobra.Command, args []string) error {
			app, rest, err := resolve(args, 1, 1, "env edit [app] <env>")
			if err != nil {
				return err
			}
			env := rest[0]
			if _, err := app.Env(env); err != nil {
				return err
			}
			c, cancel := ctx()
			out, err := vps.PullEnv(c, app, env)
			cancel()
			if err != nil {
				return err
			}
			saved, err := editor.Run(app.Name+"/"+env+"  "+vps.EnvFilePath(app.Name, env), out, func(content string) error {
				c, cancel := ctx()
				defer cancel()
				return vps.PushEnv(c, app, env, []byte(content))
			})
			if err != nil {
				return err
			}
			if !saved {
				fmt.Println(sDim.Render("No changes saved."))
				return nil
			}
			fmt.Println(sOK.Render("✓ ") + "Saved " + app.Name + "/" + env + " env on the server")
			if noRedeploy {
				fmt.Println(sDim.Render("Apply with: scarlet redeploy " + app.Name + " " + env))
				return nil
			}
			k, err := currentOn(app, env)
			if err != nil {
				fmt.Println(sDim.Render("Nothing deployed yet; the next deploy picks it up."))
				return nil
			}
			ok := true
			if err := huh.NewConfirm().Title(fmt.Sprintf("Redeploy %s/%s now to apply it?", app.Name, env)).
				Value(&ok).Run(); err != nil {
				return err
			}
			if !ok {
				fmt.Println(sDim.Render("Apply later with: scarlet redeploy " + app.Name + " " + env))
				return nil
			}
			return doDeploy(app, env, k.SHA, k.Message, true)
		},
	}
	edit.Flags().BoolVar(&noRedeploy, "no-redeploy", false, "don't offer to redeploy after saving")
	c.AddCommand(push, pull, edit)
	return c
}

// ---- remove ----

func removeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "remove <app>",
		Short: "Delete an app from its server (containers, routes, config, env files)",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			app, _, err := resolve(args, 0, 0, "remove <app>")
			if err != nil {
				return err
			}
			if app.Name != args[0] {
				return fmt.Errorf("no app named %q", args[0])
			}
			var typed string
			err = huh.NewInput().
				Title(fmt.Sprintf("This deletes %s from %s, including its env files. Type the app name to confirm:", app.Name, app.ServerName)).
				Value(&typed).Run()
			if err != nil {
				return err
			}
			if typed != app.Name {
				return errors.New("name didn't match, nothing removed")
			}
			c, cancel := ctx()
			defer cancel()
			if err := vps.RemoveApp(c, app, os.Stdout); err != nil {
				return err
			}
			fmt.Println(sDim.Render("The GitHub workflow is still in " + app.Repo + "; delete .github/workflows/scarlet.yml there to stop builds."))
			return nil
		},
	}
}

// ---- server ----

func serverCmd() *cobra.Command {
	c := &cobra.Command{Use: "server", Short: "Manage the servers you deploy to"}

	var name string
	add := &cobra.Command{
		Use:   "add <user@host[:port]>",
		Short: "Add a server (checks SSH, offers to set it up if needed)",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			s, err := config.ParseServer(args[0])
			if err != nil {
				return err
			}
			if s.User == "" {
				return errors.New("include the SSH user, e.g. deploy@" + s.Host)
			}
			if name == "" {
				name = s.Host
			}
			if !config.ValidName(name) && name != s.Host {
				return errors.New("nickname must be lowercase letters, digits and dashes")
			}
			c, cancel := ctx()
			defer cancel()
			if err := initflow.EnsureServer(c, s); err != nil {
				return err
			}
			g, err := config.LoadGlobal()
			if err != nil {
				return err
			}
			if err := g.Remember(name, s); err != nil {
				return err
			}
			fmt.Println(sOK.Render("✓ ") + "Added " + name + ". Run " + sHead.Render("scarlet") + " to see its apps.")
			return nil
		},
	}
	add.Flags().StringVarP(&name, "name", "n", "", "nickname, e.g. prod-1 (default: the host)")

	list := &cobra.Command{
		Use:   "list",
		Short: "List known servers",
		RunE: func(*cobra.Command, []string) error {
			g, err := config.LoadGlobal()
			if err != nil {
				return err
			}
			if len(g.Servers) == 0 {
				fmt.Println(sDim.Render("No servers yet. Add one with `scarlet server add user@host`."))
			}
			for _, n := range g.ServerNames() {
				fmt.Printf(" %-20s %s\n", n, sDim.Render(g.Servers[n].String()))
			}
			return nil
		},
	}

	rm := &cobra.Command{
		Use:   "remove <nickname>",
		Short: "Forget a server on this machine (doesn't touch the server)",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			g, err := config.LoadGlobal()
			if err != nil {
				return err
			}
			if err := g.Forget(args[0]); err != nil {
				return err
			}
			fmt.Println(sOK.Render("✓ ") + "Forgot " + args[0])
			return nil
		},
	}

	setup := &cobra.Command{
		Use:   "setup [nickname|user@host]",
		Short: "Install/repair Docker and scarlet's directories, and (re)detect the reverse proxy",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			flag := serverFlag
			if len(args) == 1 {
				flag = args[0]
			}
			servers, err := fleet.Servers(flag)
			if err != nil {
				return err
			}
			if len(servers) != 1 {
				return errors.New("several known servers; pass one: scarlet server setup <nickname>")
			}
			c, cancel := ctx()
			defer cancel()
			return initflow.SetupServer(c, servers[0].Server)
		},
	}

	stats := &cobra.Command{
		Use:   "stats [nickname|user@host]",
		Short: "Show CPU, RAM, storage, Docker disk usage and per-container stats for a server",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			flag := serverFlag
			if len(args) == 1 {
				flag = args[0]
			}
			servers, err := fleet.Servers(flag)
			if err != nil {
				return err
			}
			type res struct {
				ov  *vps.Overview
				err error
			}
			out := make([]res, len(servers))
			var wg sync.WaitGroup
			for i, s := range servers {
				wg.Add(1)
				go func() {
					defer wg.Done()
					c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
					defer cancel()
					ov, err := vps.LoadServerStats(c, s.Name, s.Server)
					out[i] = res{ov, err}
				}()
			}
			wg.Wait()
			for i, s := range servers {
				if i > 0 {
					fmt.Println()
				}
				if out[i].err != nil {
					fmt.Println(sHead.Render(s.Name) + sDim.Render("  "+s.Server.String()))
					fmt.Println(sErr.Render(" unreachable: " + out[i].err.Error()))
					continue
				}
				fmt.Print(tui.RenderServerStats(s.Name, s.Server, out[i].ov, 100))
			}
			return nil
		},
	}

	c.AddCommand(add, list, rm, setup, stats)
	return c
}

// ---- update ----

func updateCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "update",
		Short: "Update scarlet to the newest release",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			fmt.Println(sDim.Render("Checking " + update.Repo + " for a newer release…"))
			res, err := update.Run(Version)
			if err != nil {
				return err
			}
			if !res.Updated {
				fmt.Println(sOK.Render("✓ ") + "Already on the newest version, " + res.To)
				return nil
			}
			fmt.Println(sOK.Render("✓ ") + "Updated " + res.From + " → " + res.To)
			// The new binary carries the new skill; let it refresh the
			// installed copy (no-op when the skill was never installed).
			if exe, err := os.Executable(); err == nil {
				if out, err := exec.Command(exe, "skill", "refresh").CombinedOutput(); err == nil && len(out) > 0 {
					fmt.Print(string(out))
				}
			}
			return nil
		},
	}
}
