package cli

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"scarlet/internal/fleet"
	"scarlet/internal/gh"
	"scarlet/internal/tui"
	"scarlet/internal/vps"
)

// doctorCmd checks everything scarlet needs on this machine and on each
// saved server, and says how to fix whatever is missing.
func doctorCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check this machine and your servers are ready for scarlet",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			d := &doctor{}
			d.local()
			d.servers()
			fmt.Println()
			if d.failed > 0 {
				return fmt.Errorf("%d problem(s) found, see the fixes above", d.failed)
			}
			fmt.Println(sOK.Render("✓ ") + "All good")
			return nil
		},
	}
}

type doctor struct{ failed int }

func (d *doctor) ok(what, detail string) {
	fmt.Println(sOK.Render("  ✓ ") + what + sDim.Render(detail))
}

func (d *doctor) fail(what, fix string) {
	d.failed++
	fmt.Println(sErr.Render("  ✗ ") + what)
	for _, l := range strings.Split(fix, "\n") {
		fmt.Println(sDim.Render("      " + l))
	}
}

func (d *doctor) note(what, detail string) {
	fmt.Println(sWarn.Render("  ! ") + what + sDim.Render(detail))
}

func onWindows() bool { return runtime.GOOS == "windows" }

// install returns the platform-appropriate install hint.
func install(win, mac, linux string) string {
	switch runtime.GOOS {
	case "windows":
		return win
	case "darwin":
		return mac
	}
	return linux
}

func (d *doctor) local() {
	fmt.Println(sHead.Render("This machine") + sDim.Render("  scarlet "+Version+", "+runtime.GOOS+"/"+runtime.GOARCH))

	if _, err := exec.LookPath("git"); err != nil {
		d.fail("git not found", install("winget install Git.Git", "xcode-select --install", "install git with your package manager"))
	} else {
		d.ok("git", "")
	}

	if _, err := exec.LookPath("gh"); err != nil {
		d.fail("GitHub CLI (gh) not found", install("winget install GitHub.cli", "brew install gh", "https://cli.github.com")+"\nthen: gh auth login")
	} else if login, err := gh.Login(); err != nil || login == "" {
		d.fail("gh is not logged in", "gh auth login")
	} else {
		d.ok("gh", ", logged in as "+login+" (deploys are credited to this user)")
		if a, err := gh.Auth(); err == nil && !a.CanPushWorkflows() {
			d.fail("gh's token can't push workflow files",
				"git pushes over HTTPS with gh's token, and GitHub rejects changes to .github/workflows\n"+
					"without the workflow scope, so `scarlet init` couldn't push its workflow. Fix:\n"+
					"  gh auth refresh -h github.com -s workflow")
		}
	}

	if _, err := exec.LookPath("ssh"); err != nil {
		d.fail("ssh not found", install(
			"Settings → System → Optional features → add \"OpenSSH Client\"",
			"ssh ships with macOS; check your PATH",
			"install openssh-client with your package manager"))
	} else {
		d.ok("ssh", "")
	}

	if _, err := exec.LookPath("docker"); err != nil {
		d.note("Docker not installed", ", optional: needed for `scarlet check`, which builds and runs your image like a deploy")
	} else if exec.Command("docker", "info").Run() != nil {
		d.note("Docker installed but not running", ", optional: start it to use `scarlet check`")
	} else {
		d.ok("Docker", ", `scarlet check` can build and run images locally")
	}
}

func (d *doctor) servers() {
	servers, err := fleet.Servers(serverFlag)
	fmt.Println()
	fmt.Println(sHead.Render("Servers"))
	if err != nil {
		d.fail("no servers saved", "scarlet server add user@host --name <nickname>")
		return
	}

	// Check all servers at once; each takes up to ssh's 10s connect timeout.
	type result struct {
		facts vps.Facts
		err   error
	}
	results := make([]result, len(servers))
	var wg sync.WaitGroup
	for i, s := range servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			f, err := vps.Check(c, s.Server)
			results[i] = result{f, err}
		}()
	}
	wg.Wait()

	for i, s := range servers {
		name := s.Name + sDim.Render("  "+s.Server.String())
		r := results[i]
		if r.err != nil {
			d.fail(name+" unreachable", sshFix(s.Server.String(), r.err))
			continue
		}
		var problems []string
		switch r.facts["docker"] {
		case "ok":
		case "noaccess":
			problems = append(problems, "your ssh user can't run docker. On the server: sudo usermod -aG docker $USER, then log in again")
		default:
			problems = append(problems, "Docker isn't installed. Run: scarlet server setup "+s.Name)
		}
		if !r.facts.OK("setup") {
			problems = append(problems, "not set up for scarlet. Run: scarlet server setup "+s.Name)
		}
		if !r.facts.OK("ghcr") {
			problems = append(problems, "this ssh user isn't logged in to ghcr.io, so private images won't pull.\nRe-run `scarlet init` in a project on this server, or log in as the user who already is")
		}
		diskPct, hasDisk := parseFactInt(r.facts["disk_pct"])
		diskAvailKB, _ := strconv.ParseUint(r.facts["disk_avail_kb"], 10, 64)
		memPct, hasMem := parseFactInt(r.facts["mem_pct"])
		if hasDisk && diskPct >= 92 {
			problems = append(problems, fmt.Sprintf("disk is %d%% full (%s free). Deploys may fail to pull images.\nInspect with `scarlet server stats %s` and clean unused Docker images/cache on the server:\n  docker image prune -f && docker builder prune -f",
				diskPct, tui.FormatBytes(diskAvailKB*1024), s.Name))
		}
		if len(problems) > 0 {
			d.fail(name, strings.Join(problems, "\n"))
			continue
		}
		var detail []string
		if hasDisk {
			detail = append(detail, fmt.Sprintf("disk %d%% (%s free)", diskPct, tui.FormatBytes(diskAvailKB*1024)))
		}
		if hasMem {
			detail = append(detail, fmt.Sprintf("RAM %d%%", memPct))
		}
		suffix := ""
		if len(detail) > 0 {
			suffix = "  " + strings.Join(detail, " · ")
		}
		if (hasDisk && diskPct >= 80) || (hasMem && memPct >= 85) {
			d.note(name, suffix+" (getting tight; run `scarlet server stats "+s.Name+"`)")
		} else {
			d.ok(name, suffix)
		}
	}
}

func parseFactInt(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	v, err := strconv.Atoi(s)
	return v, err == nil
}

// sshFix turns an ssh failure into the likely fix.
func sshFix(target string, err error) string {
	msg := err.Error()
	var ee *vps.ExitError
	if errors.As(err, &ee) {
		msg = ee.Error()
	}
	switch {
	case strings.Contains(msg, "no `ssh` client"):
		return msg
	case strings.Contains(msg, "Permission denied"), strings.Contains(msg, "passphrase"):
		fix := "ssh couldn't log in without asking for a password or passphrase (scarlet never types one).\n" +
			"Check that this works without a prompt: ssh " + target + " true\n"
		if onWindows() {
			return fix + "If your key has a passphrase, load it into the Windows ssh-agent once (PowerShell as Administrator):\n" +
				"  Get-Service ssh-agent | Set-Service -StartupType Automatic\n" +
				"  Start-Service ssh-agent\n" +
				"then, in a normal PowerShell: ssh-add"
		}
		return fix + "If your key has a passphrase, add it to your agent: ssh-add"
	case strings.Contains(msg, "Host key verification failed"):
		return "this server's host key isn't trusted yet. Connect once by hand and accept it:\n  ssh " + target
	case strings.Contains(msg, "timed out"), strings.Contains(msg, "Could not resolve"), strings.Contains(msg, "Connection refused"):
		return msg + "\nCheck the address, and that the server is up and reachable from your network"
	}
	return msg
}
