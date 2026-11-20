# scarlet

Build every commit, deploy any of them to your servers.

- **CI**: GitHub Actions builds a Docker image for every push to `main`, tags it with the commit SHA and pushes it to GHCR. Only the newest 20 images are kept.
- **CD**: `scarlet` points staging or production at any commit. Deploying pulls that exact image, health-checks it, switches traffic with no downtime, and removes the old container. Nothing gets rebuilt, so promoting and rolling back take seconds.
- **Team + multiple servers**: each app's config lives on its server, so anyone with SSH access sees the same thing. Deploys are attributed to their GitHub user and locked per environment.

## Install

Requirements: Go 1.22+, `git`, the [GitHub CLI](https://cli.github.com) (`gh auth login`), and key-based `ssh` to your servers.

```sh
go install .                                          # puts `scarlet` in ~/go/bin
echo 'export PATH="$HOME/go/bin:$PATH"' >> ~/.zshrc   # once, if ~/go/bin isn't on your PATH
```

## Getting started

**Set up a project.** Run this inside the project's repo. It needs a `Dockerfile` at the root.

```sh
cd my-app
scarlet init
```

It asks which server to use (and prepares it if needed). Then it asks for the app name, port, health check, staging/production domains and optional `.env` files. It saves the config on the server, writes `.github/workflows/scarlet.yml`, and offers to commit and push it, which starts the first build. Re-running `init` updates the existing app.

**A teammate joining** runs, once per server:

```sh
scarlet server add deploy@1.2.3.4 --name prod-1
```

**Daily use** works from any directory:

```sh
scarlet
```

The dashboard goes servers → apps → commit history. The server screen is skipped when you only have one. If you run it inside a set-up repo, it opens that app directly.

- **Apps screen**: shows, for each app, what's on staging and production: the commit message, how long ago, how far behind main it is, who deployed it, and memory. `o` toggles containers scarlet doesn't manage.
- **History screen**: `s` deploy to staging · `p` deploy to production · `P` promote staging → production · `R` redeploy · `l` follow logs · `b` rebuild an expired commit · `o`/`O` open the commit/run · `esc` back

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
| `scarlet logs [app] <env> [-f]` | Container logs |
| `scarlet env push [app] <env> <file>` / `env pull` | Env vars, stored on the server and never in git |
| `scarlet remove <app>` | Delete an app from its server |
| `scarlet server add/list/remove/setup` | Manage servers |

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
  caddy/sites/<app>.<env>.caddy  one route per app/environment
  caddy/Caddyfile                only in scarlet-caddy mode
  apps/<app>/app.yaml            the app's config (written by `scarlet init`)
  apps/<app>/<env>.env           chmod 600, passed with --env-file
  apps/<app>/history.log         every deploy: time, env, commit, who, message
```

Containers are labelled with the app, environment, commit, message and who deployed them, and the labels are what scarlet reads. Your app gets `PORT` set and should listen on it.

A deploy goes through these steps:

1. Take a per-environment lock, so two people can't deploy the same environment at once.
2. Pull `image:sha` and start it next to the old container.
3. Wait for the health check. Abort right away if the container crash-loops.
4. Switch the Caddy route and reload it gracefully.
5. Stop the old container.
6. Prune old images.

If any step fails, the old version keeps serving. Environments without a domain use `host_port`, which means a few seconds of downtime per deploy.

## Tests

```sh
go test ./...
SCARLET_E2E=1 go test ./internal/vps -run E2E -v   # real deploys against local Docker
```
