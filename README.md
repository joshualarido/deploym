# scarlet

Build every commit, deploy any of them to your VPS.

- **CI**: GitHub Actions builds a Docker image for every push to `main`, tags it with the commit SHA and pushes it to GHCR. Only the newest 20 images are kept.
- **CD**: `scarlet` points staging or production at any commit. Deploying pulls that exact image on the VPS, health-checks it, switches traffic, and removes the old container. Nothing gets rebuilt, so promoting and rolling back take seconds.
- **Several apps per server**: Caddy routes each domain with automatic HTTPS, and `scarlet apps` shows everything running.

## Requirements

- Your machine: Go 1.22+, `git`, the [GitHub CLI](https://cli.github.com) (`gh auth login`), and key-based `ssh` to the server.
- Server: any Linux VPS. `scarlet init` installs Docker and Caddy if they're missing.
- Repo: a `Dockerfile` at the root.

```sh
go install .        # or: go build -o bin/scarlet .
```

## Usage

```sh
cd your-app
scarlet init        # asks a few questions, writes scarlet.yaml + .github/workflows/scarlet.yml,
                    # prepares the VPS, then commits and pushes so the first build starts
scarlet             # dashboard: main's history with build status and env markers
```

Dashboard keys: `s` deploy to staging · `p` deploy to production · `P` promote staging → production · `R` redeploy · `b` rebuild an expired commit · `a` all apps on the server · `o`/`O` open the commit/run · `r` refresh · `q` quit

Non-interactive commands:

| Command | What it does |
|---|---|
| `scarlet apps [-a] [-s server]` | Everything running on your server(s), with CPU and memory |
| `scarlet status` | This app's environments plus recent deploys |
| `scarlet deploy <env> [commit]` | Deploy a commit (default: the newest successful build) |
| `scarlet promote` | Deploy staging's commit to production |
| `scarlet redeploy <env>` | Recreate the container, e.g. after `env push` |
| `scarlet rollback <env>` | Go back to the previously deployed commit |
| `scarlet logs <env> [-f] [-n 100]` | Container logs |
| `scarlet env push <env> <file>` / `env pull <env>` | Env vars, stored on the server and never in git |
| `scarlet server setup [server]` / `server list` | Bootstrap or repair a server |

Production deploys ask for confirmation. Pass `-y` to skip it in scripts.

## How it works on the server

```
/opt/scarlet/
  caddy/Caddyfile            imports sites/*.caddy
  caddy/sites/<app>-<env>.caddy
  apps/<app>/<env>.env       chmod 600, passed with --env-file
  apps/<app>/history.log     one line per deploy (used by rollback)
```

Containers are named `scarlet-<app>-<env>-<timestamp>` and labelled `scarlet.app`, `scarlet.env` and `scarlet.sha`. The labels are the source of truth for what's deployed. Your app gets `PORT` set, and should listen on it.

A deploy goes through these steps:

1. Pull `image:sha`.
2. Start the new container next to the old one.
3. Wait for the health check (2xx/3xx on `healthcheck`). Abort if the container crashes or the check times out.
4. Rewrite the Caddy site and reload it gracefully.
5. Stop the old container.
6. Prune old images, keeping the 3 newest.

If any step fails, the old version keeps serving. Environments without a domain use `host_port`, which means a few seconds of downtime per deploy.

## Tests

```sh
go test ./...
SCARLET_E2E=1 go test ./internal/vps -run E2E -v   # real deploys against local Docker
```
