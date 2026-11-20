package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"scarlet/internal/check"
	"scarlet/internal/config"
	"scarlet/internal/fleet"
	"scarlet/internal/gh"
	"scarlet/internal/vps"
)

func checkCmd() *cobra.Command {
	var (
		envFile, env, health, release, domain, dockerfile string
		port                                              int
		volumes                                           []string
		asJSON, verbose, noServer                         bool
	)
	c := &cobra.Command{
		Use:   "check",
		Short: "Build and run this repo's image the way scarlet deploys it, and report what would break",
		Long: `Builds the image with local Docker, runs it like a deploy would (PORT, env file,
volumes, release command) and checks that it boots, listens on PORT, passes its
health check, accepts requests for its domain, and stops on SIGTERM. It also flags
dev servers, data written outside volumes and migrations that would never run.

Inside a repo already set up with scarlet, the port, health path, volumes, release
command and domain come from the app's config on the server; flags override them.
The env file defaults to staging.env (or .env.staging).

Exits 1 when any check fails. --json prints the report for scripts and agents.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			root, err := repoRoot()
			if err != nil {
				return err
			}
			o := check.Options{Context: root}
			fl := cmd.Flags()
			fromApp := false
			if !noServer {
				if app := appForRepo(); app != nil {
					fromApp = true
					applyApp(&o, app, env)
					if !fl.Changed("dockerfile") && app.Dockerfile != "" {
						dockerfile = app.Dockerfile
					}
					if !asJSON {
						fmt.Println(sDim.Render("Using " + app.Name + "'s config from " + app.ServerName + " (--no-server to skip)"))
					}
				}
			}
			if fl.Changed("port") {
				o.Port = port
			}
			if fl.Changed("health") {
				o.Health = health
			} else if !fromApp {
				o.Health = "/"
			}
			if fl.Changed("release") {
				o.Release = release
			}
			if fl.Changed("domain") {
				o.Domain = domain
			}
			if fl.Changed("volume") {
				o.Volumes = nil
				for _, raw := range volumes {
					v, err := config.ParseVolume(raw)
					if err != nil {
						return err
					}
					o.Volumes = append(o.Volumes, v)
				}
			}
			o.Dockerfile = filepath.Join(root, dockerfile)
			if _, err := os.Stat(o.Dockerfile); err != nil {
				return fmt.Errorf("no %s in %s. Write one (or run `scarlet init` to generate one) first", dockerfile, root)
			}
			if fl.Changed("env-file") {
				o.EnvFile = envFile
			} else if f := check.DetectEnvFile(root, env); f != "" {
				o.EnvFile = filepath.Join(root, f)
			}
			if o.EnvFile != "" && !filepath.IsAbs(o.EnvFile) {
				o.EnvFile, _ = filepath.Abs(o.EnvFile)
			}

			if !asJSON {
				what := "Checking " + rel(root, o.Dockerfile)
				if o.EnvFile != "" {
					what += " with " + rel(root, o.EnvFile)
				}
				fmt.Println(sHead.Render("scarlet check") + sDim.Render("  "+what))
				if verbose {
					o.Log = os.Stdout
				} else {
					fmt.Println(sDim.Render("Building and running the image (-v shows the build output)…"))
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
			defer cancel()
			rep, err := check.Run(ctx, o)
			if err != nil {
				return err
			}
			if asJSON {
				enc := json.NewEncoder(os.Stdout)
				enc.SetIndent("", "  ")
				_ = enc.Encode(rep)
			} else {
				printReport(os.Stdout, rep)
			}
			if !rep.OK {
				if asJSON {
					os.Exit(1)
				}
				return errors.New("some checks failed, see the hints above")
			}
			return nil
		},
	}
	f := c.Flags()
	f.StringVar(&envFile, "env-file", "", "env file to run with (default: staging.env or .env.staging if present)")
	f.StringVar(&env, "env", config.Staging, "environment whose config and env file to use")
	f.IntVar(&port, "port", 0, "port the app listens on; scarlet sets PORT to it (default: app config, then EXPOSE, then 3000)")
	f.StringVar(&health, "health", "", "health check path (default: app config, else /)")
	f.StringArrayVar(&volumes, "volume", nil, "volume as name:/path (repeatable)")
	f.StringVar(&release, "release", "", "release command to run before starting, e.g. 'npx prisma migrate deploy'")
	f.StringVar(&domain, "domain", "", "domain the app must accept in the Host header")
	f.StringVar(&dockerfile, "dockerfile", "Dockerfile", "Dockerfile path, relative to the repo root")
	f.BoolVar(&asJSON, "json", false, "print the report as JSON")
	f.BoolVarP(&verbose, "verbose", "v", false, "show build and release output")
	f.BoolVar(&noServer, "no-server", false, "don't read the app's config from the server")
	return c
}

func repoRoot() (string, error) {
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		wd, werr := os.Getwd()
		if werr != nil {
			return "", werr
		}
		return wd, nil
	}
	return strings.TrimSpace(string(out)), nil
}

// appForRepo finds the scarlet app for the current repo, if any, without
// failing when servers are unreachable.
func appForRepo() *config.App {
	repo := gh.LocalRepo()
	if repo == "" {
		return nil
	}
	servers, err := fleet.Servers(serverFlag)
	if err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if apps := fleet.ForRepo(fleet.Load(ctx, servers, vps.OverviewOpts{}), repo); len(apps) == 1 {
		return apps[0]
	}
	return nil
}

func applyApp(o *check.Options, app *config.App, env string) {
	o.Port = app.Port
	o.Health = app.Healthcheck
	o.Release = app.Release
	o.Volumes = app.ParsedVolumes()
	if e, ok := app.Environments[env]; ok && e.Domain != "" {
		o.Domain = e.Domain
	}
}

func printReport(w io.Writer, r *check.Report) {
	fmt.Fprintln(w)
	for _, c := range r.Checks {
		var mark string
		switch c.Status {
		case check.Pass:
			mark = sOK.Render("✓")
		case check.Fail:
			mark = sErr.Render("✗")
		case check.Warn:
			mark = sWarn.Render("!")
		default:
			mark = sDim.Render("–")
		}
		first, rest, _ := strings.Cut(c.Message, "\n")
		label := fmt.Sprintf("%-10s", c.ID)
		if c.Status == check.Skip {
			fmt.Fprintln(w, " "+mark+" "+sDim.Render(label+" skipped: "+first))
			continue
		}
		fmt.Fprintln(w, " "+mark+" "+sDim.Render(label)+" "+first)
		for _, l := range strings.Split(rest, "\n") {
			if l = strings.TrimRight(l, " "); l != "" {
				fmt.Fprintln(w, sDim.Render(l))
			}
		}
		if c.Hint != "" && c.Status != check.Pass {
			fmt.Fprintln(w, sDim.Render("   → "+c.Hint))
		}
	}
	fmt.Fprintln(w)
	if r.OK {
		fmt.Fprintln(w, sOK.Render("✓ ")+fmt.Sprintf("Ready for scarlet (port %d, health %s)", r.Port, orDash(r.Health)))
	}
}

func orDash(s string) string {
	if s == "" {
		return "–"
	}
	return s
}

func rel(root, p string) string {
	if r, err := filepath.Rel(root, p); err == nil && !strings.HasPrefix(r, "..") {
		return r
	}
	return p
}
