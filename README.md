# scarlet

Build every commit, deploy any of them to your servers.

- **CI**: GitHub Actions builds a Docker image for every push to `main`, tags it with the commit SHA and pushes it to GHCR. Only the newest 20 images are kept.
- **CD**: `scarlet` points staging or production at any commit. Deploying pulls that exact image, health-checks it, switches traffic with no downtime, and removes the old container. Nothing gets rebuilt, so promoting and rolling back take seconds.
- **Team + multiple servers**: each app's config lives on its server, so anyone with SSH access sees the same thing. Deploys are attributed to their GitHub user and locked per environment.

## Install

You need `git`, `ssh` that can log in to your servers with a key (no password prompt), and the [GitHub CLI](https://cli.github.com), logged in with `gh auth login`. The repo is private, so scarlet is downloaded through `gh`.

**Windows** (PowerShell). The OpenSSH client comes with Windows 10 and 11.

```powershell
winget install GitHub.cli             # skip what you already have,
winget install Git.Git                # then reopen PowerShell
gh auth login

$dir = "$env:LOCALAPPDATA\Programs\scarlet"
New-Item -ItemType Directory -Force $dir | Out-Null
gh release download -R Artefak-Works/scarlet-cli -p scarlet_windows_amd64.exe -O "$dir\scarlet.exe" --clobber
[Environment]::SetEnvironmentVariable("Path", [Environment]::GetEnvironmentVariable("Path", "User") + ";$dir", "User")
```

Reopen PowerShell, then run `scarlet doctor`. On an ARM laptop, use `scarlet_windows_arm64.exe` instead.

**macOS / Linux**

```sh
mkdir -p ~/.local/bin
gh release download -R Artefak-Works/scarlet-cli --clobber -O ~/.local/bin/scarlet \
  -p "scarlet_$(uname -s | tr A-Z a-z)_$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')"
chmod +x ~/.local/bin/scarlet          # make sure ~/.local/bin is on your PATH
```

After that, `scarlet update` installs new releases. To build from source instead you need Go 1.26+: `go install .` in this repo.

### Joining as a teammate

1. Install scarlet (above).
2. Add each server you already have SSH access to: `scarlet server add deploy@1.2.3.4 --name prod-1`.
3. Run `scarlet doctor`. It checks your tools and every server, and prints the fix for anything that's off.
4. Run `scarlet`.

App config lives on the servers, so you see the same apps and history as everyone else. Deploys are credited to your GitHub login. Docker on your own machine is optional: it's only needed for `scarlet check`.

If you log in to a server as a different Linux user than whoever set it up, `doctor` may report that your user can't run docker or isn't logged in to ghcr.io. It tells you how to fix both.

## Getting started

**Set up a project.** Run this inside the project's repo. It needs a `Dockerfile` at the root.

```sh
cd my-app
scarlet init
```

It asks which server to use (and prepares it if needed). Then it asks for the app name, port, health check, volumes, a release command, staging/production domains (optionally a path on a shared domain) and optional env files. Before saving anything it offers to run `scarlet check` with those answers. If the repo has `staging.env` / `production.env` (or `.env.staging` / `.env.production`), it offers to upload those; a plain `.env` is never picked up automatically. It saves the config on the server, writes `.github/workflows/scarlet.yml`, and offers to commit and push it, which starts the first build. Re-running `init` updates the existing app.

### Making a project deployable

An image works with scarlet when it:

1. listens on the app's port (scarlet sets `PORT` to it) on all interfaces,
2. answers the health path with 2xx/3xx once it's ready,
3. stops within 10 seconds of SIGTERM (exec-form `CMD`),
4. keeps data that must survive a deploy in a declared volume,
5. runs migrations as the release command, not at startup,
6. is the same image in staging and production (per-environment values come from env vars at runtime),
7. is a production build, not a dev server.

`scarlet check` proves it. It builds the image with local Docker and runs it the way a deploy would (same `PORT`, env file, volumes and release command), then reports each check with a hint:

```
$ scarlet check --health /health --volume data:/app/data --release 'npx prisma migrate deploy'
 ✓ dev-server Runs a production command: node dist/src/index.js
 ✓ state      No data written outside declared volumes (that scarlet can see)
 ✓ build      Image builds
 ✗ release    The release command `npx prisma migrate deploy` failed:
   Error: Could not find Prisma Schema that is required for this command.
   → Make sure the tool it calls and its files (e.g. migrations) are in the runtime image.
```

It also flags dev servers (including through npm scripts), SQLite files outside volumes, migrations with no release command, URLs baked in at build time, an app listening on the wrong port or only on localhost, and Vite-style Host checks that would reject the real domain. Inside a set-up repo it uses the app's config from the server; flags override it. `--json` gives the same report to scripts and agents, and the exit status is 1 when anything fails.

**Let an agent do the fixing.** `scarlet skill install` installs a skill (in `~/.claude/skills`, `--project` for the repo) that teaches a coding agent this contract and the check → fix → check loop. Then ask it to "make this repo deployable with scarlet". It edits the repo and tells you what to enter in `scarlet init`; it never pushes or touches the server. `scarlet skill show` prints the skill for agents that don't read SKILL.md files.

### Volumes, release commands and path routes

These live in the app's config and are asked for by `scarlet init`:

```yaml
volumes:
  - data:/app/data                 # named volume, one per environment
release: npx prisma migrate deploy # once per deploy, before traffic switches
environments:
  staging:
    domain: staging.example.com
    path: /api                     # only staging.example.com/api/* goes to this app
    strip_path: true               # the app sees /users, not /api/users
  production:
    domain: example.com
    paths: [/api, /.well-known]    # claim multiple path prefixes (e.g. API + OAuth/MCP discovery) while the frontend keeps /
```

- **Volumes** are named Docker volumes, `scarlet-<app>-<env>-<name>`, so staging never touches production's data. `scarlet remove` keeps them and prints how to delete them.
- **The release command** runs in a one-off container of the new image with the env file and volumes, through `/bin/sh -c`. If it fails, the deploy stops and the current version keeps serving. The old version still serves while it runs, so migrations must be backward compatible.
- **Path routes** let a frontend and its API share one origin (no CORS, first-party cookies). Use `path:` for a single prefix or `paths:` for multiple prefixes (mutually exclusive). Two apps can't claim the same domain and path.

**A teammate joining** runs, once per server:

```sh
scarlet server add deploy@1.2.3.4 --name prod-1
```

**Daily use** works from any directory:

```sh
scarlet
```

The dashboard goes servers → apps → commit history. The server screen is skipped when you only have one. If you run it inside a set-up repo, it opens that app directly.

- **Servers screen**: shows each server's apps, running containers, and live CPU / RAM / disk health. Press `i` to inspect a server's full resource and Docker storage breakdown.
- **Apps screen**: shows the server's CPU / RAM / disk bar and, for each app, what's on staging and production: the commit message, how long ago, how far behind main it is, who deployed it, and memory. `i` opens server stats · `o` toggles containers scarlet doesn't manage.
- **History screen**: `s` deploy to staging · `p` deploy to production · `P` promote staging → production · `R` redeploy · `x` stop/start an environment · `e` edit an environment's env vars · `l` follow logs · `b` rebuild an expired commit · `o`/`O` open the commit/run · `esc` back

## Commands

Commands that act on an app take its name first. Inside a set-up repo you can leave it out.

| Command | What it does |
|---|---|
| `scarlet apps [-a]` | Every app on every server (`-a` also lists containers scarlet doesn't manage) |
| `scarlet status [app]` | What's deployed, plus recent deploys |
| `scarlet deploy [app] <env> [commit]` | Deploy a commit (default: the newest successful build) |
| `scarlet promote [app]` | Deploy staging's commit to production |
| `scarlet redeploy [app] <env>` | Recreate the container, e.g. after `env push` |
| `scarlet rollback [app] <env>` | Go back to the previously deployed commit |
| `scarlet stop [app] <env>` / `start` | Take an environment offline, or bring it back on the same commit (container, env file and volumes are kept) |
| `scarlet logs [app] <env> [-f]` | Container logs |
| `scarlet env push [app] <env> <file>` / `env pull` | Env vars, stored on the server and never in git |
| `scarlet env edit [app] <env>` | Edit the server's env file in a built-in nano-style editor (`^S` save, `^X` exit, `^K`/`^U` cut/paste line), then offer to redeploy |
| `scarlet remove <app>` | Delete an app from its server |
| `scarlet server add/list/remove/setup/stats` | Manage servers and inspect CPU / RAM / storage stats |
| `scarlet check` | Build and run the image like a deploy and report what would break (`--json` for agents) |
| `scarlet skill install` | Install the agent skill that makes a repo deployable (`--project` for the repo) |
| `scarlet doctor` | Check this machine and every server, with fixes |
| `scarlet update` | Install the newest release |

`-s <server>` limits any command to one server, if two servers have an app with the same name. Production deploys ask for confirmation; pass `-y` to skip it.

## Reverse proxy

Setup detects what the server already runs and works with it:

| Server has | scarlet does |
|---|---|
| Caddy as a system service | Adds one line, `import /opt/scarlet/caddy/sites/*.caddy`, to its Caddyfile, after asking. It backs the file up first and validates before reloading. App containers listen only on `127.0.0.1:<20000-29999>`. Deploys reload Caddy as the SSH user through Caddy's admin API, so no sudo is needed. |
| Nothing on 80/443 | Runs its own Caddy container, `scarlet-caddy`, and routes to container names |
| Something else on 80/443 (nginx, a Caddy container it didn't create) | Leaves it alone. Environments use host ports |

Caddy applies a new config all-or-nothing. If a route is ever rejected, the deploy aborts and every site keeps serving. Run `scarlet server setup <server>` to re-detect, for example after installing Caddy.

## On the server

```
/opt/scarlet/
  proxy.conf                     which reverse proxy mode this server uses
  caddy/routes/<app>.<env>.route route lines for each app/environment: domain, path, strip, upstream
  caddy/sites/_<domain>.caddy    generated from the routes, one site per domain
  caddy/Caddyfile                only in scarlet-caddy mode
  apps/<app>/app.yaml            the app's config (written by `scarlet init`)
  apps/<app>/<env>.env           chmod 600, passed with --env-file
  apps/<app>/history.log         every deploy: time, env, commit, who, message
```

Containers are labelled with the app, environment, commit, message and who deployed them, and the labels are what scarlet reads. Your app gets `PORT` set and should listen on it.

A deploy goes through these steps:

1. Take a per-environment lock, so two people can't deploy the same environment at once.
2. Pull `image:sha`, run the release command if there is one, then start the new container next to the old one, with the volumes mounted.
3. Wait for the health check. Abort right away if the container crash-loops.
4. Switch the route, regenerate that domain's Caddy site and reload it gracefully.
5. Stop the old container.
6. Prune old images.

If any step fails, the old version keeps serving. Environments without a domain use `host_port`, which means a few seconds of downtime per deploy.

## Releasing scarlet

Push a tag and GitHub Actions builds binaries for macOS, Linux and Windows and publishes them as a release:

```sh
git tag v0.1.0 && git push origin v0.1.0
```

Everyone then gets it with `scarlet update`. CI also runs the tests on all three systems on every push.

## Tests

```sh
go test ./...
SCARLET_E2E=1 go test ./internal/vps -run E2E -v     # real deploys against local Docker
SCARLET_E2E=1 go test ./internal/check -run E2E -v   # scarlet check against small test images
```
