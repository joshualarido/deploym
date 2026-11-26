// Package initflow implements `scarlet init` (run inside a repo): a guided
// setup that saves the app config on the server, writes the GitHub Actions workflow, prepares the VPS, and
// optionally commits and pushes so the first build starts right away.
package initflow

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"text/template"

	"github.com/charmbracelet/huh"
	"github.com/charmbracelet/lipgloss"

	"scarlet/internal/check"
	"scarlet/internal/config"
	gen "scarlet/internal/dockerfile"
	"scarlet/internal/gh"
	"scarlet/internal/vps"
)

//go:embed workflow.yml.tmpl
var workflowTmpl string

var (
	okStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
	warnStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("11"))
	dimStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	headStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("204"))
	boxStyle  = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("8")).Padding(0, 1)
)

func ok(format string, a ...any)   { fmt.Println(okStyle.Render("✓ ") + fmt.Sprintf(format, a...)) }
func warn(format string, a ...any) { fmt.Println(warnStyle.Render("! ") + fmt.Sprintf(format, a...)) }
func step(format string, a ...any) { fmt.Println(dimStyle.Render("→ ") + fmt.Sprintf(format, a...)) }

const newServer = "__new__"

func Run() error {
	fmt.Println(headStyle.Render("scarlet init") + dimStyle.Render("  set up build + deploy for this repo"))
	fmt.Println()

	root, err := gitRoot()
	if err != nil {
		return errors.New("not inside a git repository. Run `scarlet init` in the project you want to deploy")
	}
	repo, err := gh.CurrentRepo()
	if err != nil {
		return fmt.Errorf("couldn't resolve the GitHub repo: %w", err)
	}
	ok("GitHub repo %s", repo.NameWithOwner)

	dockerfile := "Dockerfile"
	var plan *gen.Plan // set when scarlet generated the Dockerfile
	if gen.Missing(root) {
		if plan, err = generateDockerfile(root); err != nil {
			return err
		}
	} else {
		ok("Found %s", dockerfile)
	}
	// GitHub builds what's committed, so uncommitted build files go in the commit too.
	var buildFiles []string
	for _, f := range []string{"Dockerfile", ".dockerignore"} {
		if uncommitted(root, f) {
			buildFiles = append(buildFiles, filepath.Join(root, f))
		}
	}
	if plan == nil && len(buildFiles) > 0 {
		warn("Your Dockerfile has changes that aren't committed; they'll be included in scarlet's commit.")
	}
	wfPath := filepath.Join(root, ".github", "workflows", gh.Workflow)

	// ---- server ----
	server, serverName, err := askServer()
	if err != nil {
		return err
	}
	ctx := context.Background()
	step("Connecting to %s", server)
	if err := vps.Ping(ctx, server); err != nil {
		fmt.Println()
		warn("Can't SSH in non-interactively: %v", err)
		fmt.Println(dimStyle.Render(fmt.Sprintf("  scarlet needs key-based SSH. Try: ssh-copy-id %s", server.Target())))
		return errors.New("ssh connection failed")
	}
	ok("SSH works")

	facts, err := ensureServerReady(ctx, server)
	if err != nil {
		return err
	}
	if !facts.OK("ghcr") {
		if err := askRegistryLogin(ctx, server, repo, serverName); err != nil {
			return err
		}
	} else {
		ok("Server can pull from ghcr.io")
	}
	if g, err := config.LoadGlobal(); err == nil {
		_ = g.Remember(serverName, server)
	}

	// ---- existing apps on this server (re-running init updates in place) ----
	ov, err := vps.LoadOverview(ctx, serverName, server, vps.OverviewOpts{})
	if err != nil {
		return err
	}
	var existing *config.App
	for _, a := range ov.Apps {
		if strings.EqualFold(a.Repo, repo.NameWithOwner) {
			existing = a
			break
		}
	}
	if existing != nil {
		ok("Updating existing app %q on %s", existing.Name, serverName)
	}

	// ---- app ----
	name := sanitizeName(repo.Name())
	branch := repo.DefaultBranchRef.Name
	if branch == "" {
		branch = "main"
	}
	port := strconv.Itoa(exposedPort(filepath.Join(root, dockerfile), 3000))
	health := "/"
	if existing != nil {
		name, branch, port, health = existing.Name, existing.Branch, strconv.Itoa(existing.Port), existing.Healthcheck
	}
	portDesc := "The port your app listens on inside the container (scarlet also sets $PORT)."
	if plan != nil {
		port, health = strconv.Itoa(plan.Port), plan.Health
		portDesc = "The generated Dockerfile listens on $PORT, which scarlet sets to this. The default is fine."
	}
	nameFree := func(s string) error {
		if err := validName(s); err != nil {
			return err
		}
		if a := ov.App(s); a != nil && !strings.EqualFold(a.Repo, repo.NameWithOwner) {
			return fmt.Errorf("%q is already used on %s by %s", s, serverName, a.Repo)
		}
		return nil
	}
	err = huh.NewForm(huh.NewGroup(
		huh.NewInput().Title("App name").Description("How it shows up in scarlet, and in container names on the server.").
			Value(&name).Validate(nameFree),
		huh.NewInput().Title("Branch to build").Value(&branch).Validate(required),
		huh.NewInput().Title("Container port").Description(portDesc).
			Value(&port).Validate(validPort),
		huh.NewInput().Title("Health check path").
			Description("Must return 2xx/3xx before traffic switches over. Leave empty to only check the container stays up.").
			Value(&health).Validate(func(s string) error {
			if s != "" && !strings.HasPrefix(s, "/") {
				return errors.New("must start with /")
			}
			return nil
		}),
	)).Run()
	if err != nil {
		return err
	}

	volumes, release, err := askVolumesAndRelease(root, existing)
	if err != nil {
		return err
	}

	var prevEnvs map[string]config.Environment
	if existing != nil {
		prevEnvs = existing.Environments
	}
	proxied := facts["proxy"] == vps.ProxySystem || facts["proxy"] == vps.ProxyScarlet
	envs, err := askEnvironments(name, proxied, prevEnvs)
	if err != nil {
		return err
	}

	app := &config.App{
		Name:         name,
		Repo:         repo.NameWithOwner,
		Branch:       branch,
		Image:        "ghcr.io/" + strings.ToLower(repo.Owner()) + "/" + name,
		Dockerfile:   dockerfile,
		Context:      ".",
		Platform:     platformFor(facts["arch"]),
		Port:         atoi(port),
		Healthcheck:  health,
		Volumes:      volumes,
		Release:      release,
		Retention:    20,
		Environments: envs,
		Server:       server,
		ServerName:   serverName,
	}
	if err := app.Validate(); err != nil {
		return err
	}
	if err := routeClash(app, ov.Apps); err != nil {
		return err
	}

	var envFiles map[string]string
	if plan != nil && plan.Static {
		step("Static site: no env files needed on the server. Build-time values (like VITE_*) come from committed .env files.")
	} else if envFiles, err = chooseEnvFiles(app, root); err != nil {
		return err
	}
	if err := offerCheck(root, app, envFiles[config.Staging]); err != nil {
		return err
	}
	if err := uploadEnvFiles(ctx, app, root, envFiles); err != nil {
		return err
	}

	// ---- save ----
	if err := vps.SaveApp(ctx, app); err != nil {
		return fmt.Errorf("saving app config on server: %w", err)
	}
	ok("Saved app config on %s (%s/apps/%s/app.yaml)", serverName, vps.Root, app.Name)
	if err := writeWorkflow(wfPath, app); err != nil {
		return err
	}
	ok("Wrote %s", rel(root, wfPath))

	var domains []string
	for _, n := range app.EnvNames() {
		if d := app.Environments[n].Domain; d != "" {
			domains = append(domains, d)
		}
	}
	if len(domains) > 0 {
		warn("Point DNS for %s at %s (A/AAAA record) so HTTPS certificates can be issued.", strings.Join(domains, ", "), server.Host)
	}

	return commitAndPush(root, append(buildFiles, wfPath), branch)
}

// generateDockerfile detects the project type, shows the Dockerfile it would
// write, and writes it after confirmation.
func generateDockerfile(root string) (*gen.Plan, error) {
	plans, err := gen.Detect(root)
	if errors.Is(err, gen.ErrUnknown) {
		return nil, errors.New("there's no Dockerfile, and scarlet couldn't tell what kind of project this is " +
			"(it knows Vite/React/Vue/Svelte sites, Next.js, Node servers, Go and plain HTML). Add a Dockerfile and re-run `scarlet init`")
	} else if err != nil {
		return nil, err
	}
	plan := plans[0]
	if len(plans) > 1 {
		opts := make([]huh.Option[int], len(plans))
		for i, p := range plans {
			opts[i] = huh.NewOption(fmt.Sprintf("%s in %s", p.Label, p.Dir), i)
		}
		choice := 0
		if err := huh.NewSelect[int]().Title("No Dockerfile yet. Which app should scarlet build?").
			Options(opts...).Value(&choice).Run(); err != nil {
			return nil, err
		}
		plan = plans[choice]
	}

	where := ""
	if plan.Dir != "." {
		where = " in " + plan.Dir + "/"
	}
	ok("No Dockerfile yet. Detected a %s%s", plan.Label, where)
	fmt.Println(boxStyle.Render(strings.TrimRight(plan.Dockerfile, "\n")))
	for _, n := range plan.Notes {
		fmt.Println(dimStyle.Render("  " + n))
	}
	write := true
	if err := huh.NewConfirm().Title("Write this Dockerfile (and a .dockerignore)?").
		Description("You can edit it any time; scarlet won't overwrite it.").Value(&write).Run(); err != nil {
		return nil, err
	}
	if !write {
		return nil, errors.New("scarlet needs a Dockerfile to build images. Add your own and re-run `scarlet init`")
	}
	written, err := plan.Write(root)
	if err != nil {
		return nil, err
	}
	for _, f := range written {
		ok("Wrote %s", rel(root, f))
	}
	return &plan, nil
}

// offerCheck runs `scarlet check` with the config just entered, so a broken
// image shows up now instead of after the first deploy.
func offerCheck(root string, app *config.App, envFile string) error {
	if exec.Command("docker", "info").Run() != nil {
		step("No local Docker, so skipping `scarlet check`. GitHub will do the first build; run the check later to catch deploy problems early.")
		return nil
	}
	run := true
	if err := huh.NewConfirm().Title("Run scarlet check before saving?").
		Description("Builds the image and runs it the way a deploy would (PORT, env file, volumes, release command), " +
			"then checks the health path, the Host header and SIGTERM. Takes a minute or two.").
		Value(&run).Run(); err != nil {
		return err
	}
	if !run {
		return nil
	}
	o := check.Options{
		Context:    filepath.Join(root, app.Context),
		Dockerfile: filepath.Join(root, app.Dockerfile),
		EnvFile:    envFile,
		Port:       app.Port,
		Health:     app.Healthcheck,
		Volumes:    app.ParsedVolumes(),
		Release:    app.Release,
	}
	if e, ok := app.Environments[config.Staging]; ok && e.Domain != "" {
		o.Domain = e.Domain
	}
	step("Running scarlet check")
	rep, err := check.Run(context.Background(), o)
	if err != nil {
		return err
	}
	rep.Print(os.Stdout)
	if rep.OK {
		return nil
	}
	cont := false
	if err := huh.NewConfirm().Title("Some checks failed. Save the config anyway?").
		Description("Deploys will probably fail until these are fixed. Fix them and re-run `scarlet init`, " +
			"or run `scarlet check` on its own while you work (an agent can use `scarlet check --json`).").
		Affirmative("Save anyway").Negative("Stop here").Value(&cont).Run(); err != nil {
		return err
	}
	if !cont {
		return errors.New("stopped so you can fix the failed checks; nothing was saved, committed or pushed")
	}
	return nil
}

// askVolumesAndRelease asks for data volumes and the release command,
// suggesting them from the env file and the repo's migrations.
func askVolumesAndRelease(root string, existing *config.App) ([]string, string, error) {
	var vols []string
	release := ""
	if existing != nil {
		vols, release = existing.Volumes, existing.Release
	} else {
		if f := check.DetectEnvFile(root, config.Staging); f != "" {
			vols = check.SuggestVolumes(filepath.Join(root, f))
		}
		release = check.SuggestRelease(root)
	}
	volStr := strings.Join(vols, ", ")
	err := huh.NewForm(huh.NewGroup(
		huh.NewInput().Title("Volumes (optional)").
			Description("Directories whose data must survive deploys, as name:/path, comma-separated (e.g. data:/app/data for a SQLite file). "+
				"Each environment gets its own copy.").
			Value(&volStr).Validate(func(s string) error {
			_, err := parseVolumes(s)
			return err
		}),
		huh.NewInput().Title("Release command (optional)").
			Description("Runs once per deploy in the new image, before it gets traffic. If it fails, the deploy stops and the current version keeps serving. "+
				"e.g. npx prisma migrate deploy").
			Value(&release),
	)).Run()
	if err != nil {
		return nil, "", err
	}
	vols, _ = parseVolumes(volStr)
	return vols, strings.TrimSpace(release), nil
}

func parseVolumes(s string) ([]string, error) {
	var out []string
	for _, f := range strings.Split(s, ",") {
		if f = strings.TrimSpace(f); f == "" {
			continue
		}
		v, err := config.ParseVolume(f)
		if err != nil {
			return nil, err
		}
		out = append(out, v.String())
	}
	return out, nil
}

// uncommitted reports whether file exists and isn't committed as-is.
func uncommitted(root, file string) bool {
	if _, err := os.Stat(filepath.Join(root, file)); err != nil {
		return false
	}
	out, err := git(root, "status", "--porcelain", "--", file)
	return err == nil && out != ""
}

// ensureServerReady bootstraps the server if needed and returns its facts.
func ensureServerReady(ctx context.Context, server config.Server) (vps.Facts, error) {
	facts, err := vps.Check(ctx, server)
	if err != nil {
		return nil, err
	}
	if needsSetup(facts) {
		if err := runSetup(server, facts); err != nil {
			return nil, err
		}
		if facts, err = vps.Check(ctx, server); err != nil {
			return nil, err
		}
	}
	if facts["docker"] != "ok" {
		return nil, fmt.Errorf("%s can't run docker without sudo. If you were just added to the docker group, re-run to pick it up", server.User)
	}
	ok("Server ready (%s) · %s", facts["arch"], describeProxy(facts))
	return facts, nil
}

func needsSetup(f vps.Facts) bool {
	switch {
	case !f.OK("setup"), !f.OK("docker"), f["proxy"] == "":
		return true
	case f["proxy"] == vps.ProxySystem:
		return f["system_caddy"] != "active" || !f.OK("caddy_import")
	case f["proxy"] == vps.ProxyScarlet:
		return !f.OK("caddy")
	}
	return false
}

func describeProxy(f vps.Facts) string {
	switch f["proxy"] {
	case vps.ProxySystem:
		return fmt.Sprintf("routing through the server's Caddy %s (%s)", f["caddy_version"], f["caddyfile"])
	case vps.ProxyScarlet:
		return "routing through scarlet's Caddy container"
	}
	return "no reverse proxy (host ports only)"
}

// chooseProxy picks how domains get routed on this server, asking when it
// would change something the user already runs.
func chooseProxy(f vps.Facts) (vps.SetupOpts, error) {
	switch {
	case f["system_caddy"] == "active":
		cf := f["caddyfile"]
		use := true
		desc := fmt.Sprintf("Found Caddy %s running as a system service. scarlet will append one line to %s:\n\n"+
			"    import %s/caddy/sites/*.caddy\n\n"+
			"Your existing sites aren't touched. The file is backed up to %s.bak-scarlet and validated before "+
			"Caddy reloads; if validation fails the original is restored. Needs your sudo password once.",
			f["caddy_version"], cf, vps.Root, cf)
		if err := huh.NewConfirm().Title("Use the Caddy already running on this server?").Description(desc).
			Affirmative("Yes, add the import").Negative("No").Value(&use).Run(); err != nil {
			return vps.SetupOpts{}, err
		}
		if !use {
			warn("OK, no reverse proxy: environments will need a host port.")
			return vps.SetupOpts{Proxy: vps.ProxyNone}, nil
		}
		return vps.SetupOpts{Proxy: vps.ProxySystem, Caddyfile: cf}, nil

	case f.OK("caddy"):
		return vps.SetupOpts{Proxy: vps.ProxyScarlet}, nil

	case f["docker_caddy"] != "":
		warn("Found Caddy running in Docker (container %q). scarlet can't plug into a Caddy container it didn't create, "+
			"so domains are off on this server for now; host ports still work.", f["docker_caddy"])
		return vps.SetupOpts{Proxy: vps.ProxyNone}, nil

	case f["ports_busy"] == "1":
		warn("Ports 80/443 are used by something other than Caddy (nginx? apache?), so scarlet won't install its own. " +
			"Domains are off on this server for now; host ports still work.")
		return vps.SetupOpts{Proxy: vps.ProxyNone}, nil
	}

	install := true
	email := ""
	err := huh.NewForm(huh.NewGroup(
		huh.NewConfirm().Title("Install Caddy for domains + automatic HTTPS?").
			Description("No web server is running on ports 80/443. scarlet can run Caddy in a Docker container to route your domains.").
			Value(&install),
		huh.NewInput().Title("Email for Let's Encrypt (optional)").Value(&email),
	)).Run()
	if err != nil {
		return vps.SetupOpts{}, err
	}
	if !install {
		return vps.SetupOpts{Proxy: vps.ProxyNone}, nil
	}
	return vps.SetupOpts{Proxy: vps.ProxyScarlet, Email: strings.TrimSpace(email)}, nil
}

func runSetup(server config.Server, f vps.Facts) error {
	if !f.OK("docker") || !f.OK("setup") {
		what := "creates /opt/scarlet and a docker network"
		if f["docker"] == "missing" {
			what = "installs Docker, " + what
		}
		doSetup := true
		if err := huh.NewConfirm().Title("Prepare this server for scarlet?").
			Description("This " + what + ". May ask for your sudo password.").Value(&doSetup).Run(); err != nil {
			return err
		}
		if !doSetup {
			return errors.New("server setup is required; re-run when ready")
		}
	}
	opts, err := chooseProxy(f)
	if err != nil {
		return err
	}
	if err := vps.Setup(server, opts); err != nil {
		return fmt.Errorf("server setup failed: %w", err)
	}
	return nil
}

// EnsureServer is used by `scarlet server add` to check/bootstrap a server.
func EnsureServer(ctx context.Context, server config.Server) error {
	if err := vps.Ping(ctx, server); err != nil {
		return fmt.Errorf("can't SSH in non-interactively (%v). scarlet needs key-based SSH: ssh-copy-id %s", err, server.Target())
	}
	ok("SSH works")
	_, err := ensureServerReady(ctx, server)
	return err
}

// SetupServer re-runs setup and proxy detection (`scarlet server setup`).
func SetupServer(ctx context.Context, server config.Server) error {
	if err := vps.Ping(ctx, server); err != nil {
		return fmt.Errorf("can't SSH in non-interactively (%v)", err)
	}
	f, err := vps.Check(ctx, server)
	if err != nil {
		return err
	}
	delete(f, "proxy") // re-detect
	if err := runSetup(server, f); err != nil {
		return err
	}
	if f, err = vps.Check(ctx, server); err != nil {
		return err
	}
	ok("Server ready · %s", describeProxy(f))
	return nil
}

func askServer() (config.Server, string, error) {
	g, _ := config.LoadGlobal()
	choice := newServer
	if g != nil && len(g.Servers) > 0 {
		opts := []huh.Option[string]{}
		for _, n := range g.ServerNames() {
			opts = append(opts, huh.NewOption(fmt.Sprintf("%s (%s)", n, g.Servers[n]), n))
		}
		opts = append(opts, huh.NewOption("+ New server", newServer))
		if err := huh.NewSelect[string]().Title("Which server?").Options(opts...).Value(&choice).Run(); err != nil {
			return config.Server{}, "", err
		}
		if choice != newServer {
			return g.Servers[choice], choice, nil
		}
	}

	var host, user, sshPort, name string
	user, sshPort = "root", "22"
	err := huh.NewForm(huh.NewGroup(
		huh.NewInput().Title("Server host or IP").Value(&host).Validate(required),
		huh.NewInput().Title("SSH user").Value(&user).Validate(required),
		huh.NewInput().Title("SSH port").Value(&sshPort).Validate(validPort),
		huh.NewInput().Title("Nickname for this server").Description("So other apps can reuse it. Defaults to the host.").Value(&name),
	)).Run()
	if err != nil {
		return config.Server{}, "", err
	}
	s := config.Server{Host: strings.TrimSpace(host), User: strings.TrimSpace(user), Port: atoi(sshPort)}
	if s.Port == 22 {
		s.Port = 0
	}
	if name = strings.TrimSpace(name); name == "" {
		name = s.Host
	}
	return s, name, nil
}

func askRegistryLogin(ctx context.Context, s config.Server, repo gh.Repo, serverName string) error {
	login := true
	desc := "Needed when the image is private (the default for GHCR packages)."
	if err := huh.NewConfirm().Title("Let the server pull images from ghcr.io?").Description(desc).Value(&login).Run(); err != nil {
		return err
	}
	if !login {
		warn("Skipped. Deploys will fail unless the GHCR package is public.")
		return nil
	}
	user, _ := gh.Login()
	if user == "" {
		user = repo.Owner()
	}
	tokenURL := "https://github.com/settings/tokens/new?scopes=read:packages&description=" + "scarlet-" + sanitizeName(serverName)
	var token string
	err := huh.NewForm(huh.NewGroup(
		huh.NewInput().Title("GitHub username").Value(&user).Validate(required),
		huh.NewInput().Title("Token with read:packages only").
			Description("Create a classic token here (read:packages only):\n"+tokenURL).
			EchoMode(huh.EchoModePassword).Value(&token).Validate(required),
	)).Run()
	if err != nil {
		return err
	}
	if err := vps.RegistryLogin(ctx, s, strings.TrimSpace(user), strings.TrimSpace(token)); err != nil {
		return fmt.Errorf("docker login on server failed: %w", err)
	}
	ok("Server logged in to ghcr.io")
	return nil
}

func askEnvironments(name string, caddy bool, prev map[string]config.Environment) (map[string]config.Environment, error) {
	envs := map[string]config.Environment{}
	defaults := map[string]string{config.Staging: "8081", config.Production: "8080"}
	for _, env := range []string{config.Staging, config.Production} {
		domain := prev[env].Domain
		hostPort := defaults[env]
		if p := prev[env].HostPort; p != 0 {
			hostPort = strconv.Itoa(p)
		}
		desc := "e.g. " + env + "." + name + ".com. Leave empty to expose a port on the server instead."
		if env == config.Production {
			desc = "e.g. " + name + ".com. Leave empty to expose a port on the server instead."
		}
		if caddy {
			if err := huh.NewInput().Title(strings.ToUpper(env[:1]) + env[1:] + " domain").Description(desc).
				Value(&domain).Validate(validDomain).Run(); err != nil {
				return nil, err
			}
		}
		domain = strings.TrimSpace(strings.ToLower(domain))
		if domain != "" {
			e, err := askPath(domain, prev[env])
			if err != nil {
				return nil, err
			}
			envs[env] = e
			continue
		}
		if err := huh.NewInput().Title(strings.ToUpper(env[:1]) + env[1:] + " host port").
			Description("Served at http://<server>:<port>. Deploys briefly stop the old container (no domain = no zero-downtime).").
			Value(&hostPort).Validate(validPort).Run(); err != nil {
			return nil, err
		}
		envs[env] = config.Environment{HostPort: atoi(hostPort)}
	}
	return envs, nil
}

// gitTracked reports whether file is committed to (or staged in) the repo.
func gitTracked(root, file string) bool {
	return exec.Command("git", "-C", root, "ls-files", "--error-unmatch", "--", file).Run() == nil
}

// routeClash reports another app on the server already serving one of
// app's domain + path combinations.
func routeClash(app *config.App, others []*config.App) error {
	for _, o := range others {
		if o.Name == app.Name {
			continue
		}
		for oenv, oe := range o.Environments {
			for env, e := range app.Environments {
				if e.Domain == "" || e.Domain != oe.Domain {
					continue
				}
				for _, p := range e.RoutePaths() {
					for _, op := range oe.RoutePaths() {
						if p == op {
							where := e.Domain
							if p != "/" {
								where += p
							}
							return fmt.Errorf("%s (%s) is already served by %s/%s. Use a different domain, or a path like /api for one of them", where, env, o.Name, oenv)
						}
					}
				}
			}
		}
	}
	return nil
}

// askPath asks whether the app gets the whole domain or one or more paths on it.
func askPath(domain string, prev config.Environment) (config.Environment, error) {
	e := config.Environment{Domain: domain}
	path := ""
	if prev.Domain == domain {
		if len(prev.Paths) > 0 {
			path = strings.Join(prev.Paths, ", ")
		} else {
			path = prev.Path
		}
	}
	parsePaths := func(s string) ([]string, error) {
		s = strings.TrimSpace(s)
		if s == "" {
			return nil, nil
		}
		var out []string
		seen := map[string]bool{}
		for _, part := range strings.Split(s, ",") {
			p := strings.TrimSpace(part)
			if !config.ValidPath(p) {
				return nil, fmt.Errorf("%q must look like /api (no trailing slash)", p)
			}
			if seen[p] {
				return nil, fmt.Errorf("duplicate path %q", p)
			}
			seen[p] = true
			out = append(out, p)
		}
		return out, nil
	}
	if err := huh.NewInput().Title("Path(s) on " + domain + " (optional)").
		Description("Only send " + domain + "/<path>/* to this app, so it can share the domain with another app, e.g. /api or /api, /.well-known next to " +
			"the frontend (same origin: no CORS, cookies just work). Leave empty for the whole domain.").
		Value(&path).Validate(func(s string) error {
		_, err := parsePaths(s)
		return err
	}).Run(); err != nil {
		return e, err
	}
	ps, err := parsePaths(path)
	if err != nil || len(ps) == 0 {
		return e, err
	}
	if len(ps) == 1 {
		e.Path = ps[0]
	} else {
		e.Paths = ps
	}
	e.StripPath = true
	if prev.Domain == domain && (prev.Path == e.Path && strings.Join(prev.Paths, ",") == strings.Join(e.Paths, ",")) {
		e.StripPath = prev.StripPath
	}
	label := strings.Join(ps, ", ")
	err = huh.NewConfirm().Title("Strip " + label + " before forwarding?").
		Description("Yes: a request for " + ps[0] + "/users reaches the app as /users. No: it arrives as " + ps[0] + "/users.").
		Value(&e.StripPath).Run()
	return e, err
}

// chooseEnvFiles picks an env file per environment (env -> absolute path),
// offering staging.env / production.env when they exist.
func chooseEnvFiles(app *config.App, root string) (map[string]string, error) {
	files := map[string]string{}
	for _, env := range app.EnvNames() {
		dest := vps.EnvFilePath(app.Name, env)
		var path string
		if found := check.DetectEnvFile(root, env); found != "" {
			if gitTracked(root, found) {
				warn("%s is committed to git. It probably holds secrets: remove it with `git rm --cached %s` and add it to .gitignore.", found, found)
			}
			use := true
			if err := huh.NewConfirm().Title(fmt.Sprintf("Found %s. Upload it for %s?", found, env)).
				Description("Stored on the server at " + dest + ", replacing what's there. Change later with `scarlet env push`.").
				Affirmative("Upload").Negative("Pick another file").
				Value(&use).Run(); err != nil {
				return nil, err
			}
			if use {
				path = found
			}
		}
		if path == "" {
			if err := huh.NewInput().Title("Env file to upload for " + env + " (optional)").
				Description("Stored on the server at " + dest + ", never in git. Leave empty to skip. Change later with `scarlet env push`.").
				Placeholder(check.EnvFileCandidates(env)[0]).
				Value(&path).Validate(func(s string) error {
				if s = strings.TrimSpace(s); s == "" {
					return nil
				}
				if !filepath.IsAbs(s) {
					s = filepath.Join(root, s)
				}
				if _, err := os.Stat(s); err != nil {
					return errors.New("no such file")
				}
				return nil
			}).Run(); err != nil {
				return nil, err
			}
		}
		if path = strings.TrimSpace(path); path == "" {
			continue
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(root, path)
		}
		files[env] = path
	}
	return files, nil
}

func uploadEnvFiles(ctx context.Context, app *config.App, root string, files map[string]string) error {
	for _, env := range app.EnvNames() {
		path, found := files[env]
		if !found {
			continue
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if err := vps.PushEnv(ctx, app, env, b); err != nil {
			return fmt.Errorf("uploading env for %s: %w", env, err)
		}
		ok("Uploaded %s → %s", rel(root, path), env)
	}
	return nil
}

func writeWorkflow(path string, app *config.App) error {
	t, err := template.New("wf").Delims("[[", "]]").Parse(workflowTmpl)
	if err != nil {
		return err
	}
	platform := app.Platform
	if platform == "" {
		platform = "linux/amd64"
	}
	var buf bytes.Buffer
	err = t.Execute(&buf, map[string]any{
		"Branch":     app.Branch,
		"Image":      app.Image,
		"Context":    app.Context,
		"Dockerfile": app.Dockerfile,
		"Platform":   platform,
		"NeedsQEMU":  platform != "linux/amd64",
		"Retention":  app.Retention,
		"Package":    app.Image[strings.LastIndex(app.Image, "/")+1:],
	})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, buf.Bytes(), 0o644)
}

func commitAndPush(root string, files []string, branch string) error {
	current, _ := git(root, "rev-parse", "--abbrev-ref", "HEAD")
	var names []string
	for _, f := range files {
		names = append(names, rel(root, f))
	}
	fmt.Println()
	title := fmt.Sprintf("Commit %s and push to start the first build?", strings.Join(names, ", "))
	if current != branch {
		title = fmt.Sprintf("Commit %s on %q and push? (builds start once this reaches %q)", strings.Join(names, ", "), current, branch)
	}
	doIt := true
	if err := huh.NewConfirm().Title(title).Value(&doIt).Run(); err != nil {
		return err
	}
	if !doIt {
		fmt.Println(dimStyle.Render("  When ready: git add " + strings.Join(names, " ") + " && git commit -m \"ci: set up scarlet\" && git push"))
		return nil
	}
	if _, err := git(root, append([]string{"add", "--"}, names...)...); err != nil {
		return err
	}
	if _, err := git(root, "diff", "--cached", "--quiet"); err == nil {
		ok("Nothing new to commit")
	} else {
		// Only these paths: anything else you had staged stays staged, uncommitted.
		if _, err := git(root, append([]string{"commit", "-m", "ci: set up scarlet build + deploy", "--"}, names...)...); err != nil {
			return err
		}
		ok("Committed")
	}
	if _, err := git(root, "push", "-u", "origin", "HEAD"); err != nil {
		if strings.Contains(err.Error(), "workflow") && strings.Contains(err.Error(), "scope") {
			return fmt.Errorf("%w\n\nGitHub needs the workflow scope to push %s. Run `gh auth refresh -h github.com -s workflow`, then `git push`", err, gh.Workflow)
		}
		return err
	}
	ok("Pushed %s", current)
	fmt.Println()
	fmt.Println("Next: run " + headStyle.Render("scarlet") + " (from anywhere) to watch the build and deploy it.")
	return nil
}

// ---- helpers ----

func gitRoot() (string, error) { return git(".", "rev-parse", "--show-toplevel") }

func git(dir string, args ...string) (string, error) {
	var out, errb bytes.Buffer
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(errb.String()))
	}
	return strings.TrimSpace(out.String()), nil
}

var exposeRe = regexp.MustCompile(`(?im)^\s*EXPOSE\s+(\d+)`)

func exposedPort(dockerfile string, fallback int) int {
	b, err := os.ReadFile(dockerfile)
	if err != nil {
		return fallback
	}
	if m := exposeRe.FindSubmatch(b); m != nil {
		return atoi(string(m[1]))
	}
	return fallback
}

func platformFor(arch string) string {
	switch arch {
	case "aarch64", "arm64":
		return "linux/arm64"
	case "armv7l":
		return "linux/arm/v7"
	}
	return "linux/amd64"
}

var nonName = regexp.MustCompile(`[^a-z0-9-]+`)

func sanitizeName(s string) string {
	s = nonName.ReplaceAllString(strings.ToLower(s), "-")
	s = strings.Trim(s, "-")
	if len(s) > 40 {
		s = s[:40]
	}
	return s
}

func atoi(s string) int { n, _ := strconv.Atoi(strings.TrimSpace(s)); return n }

func rel(root, p string) string {
	if r, err := filepath.Rel(root, p); err == nil {
		return r
	}
	return p
}

func required(s string) error {
	if strings.TrimSpace(s) == "" {
		return errors.New("required")
	}
	return nil
}

func validName(s string) error {
	if !config.ValidName(s) {
		return errors.New("lowercase letters, digits and dashes only")
	}
	return nil
}

func validPort(s string) error {
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 1 || n > 65535 {
		return errors.New("must be a port number")
	}
	return nil
}

var domainRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}$`)

func validDomain(s string) error {
	s = strings.TrimSpace(strings.ToLower(s))
	if s != "" && !domainRe.MatchString(s) {
		return errors.New("not a valid domain")
	}
	return nil
}
