---
name: scarlet
description: Make a project deployable with scarlet, or fix one that fails `scarlet check`. Use when the user asks to deploy a repo with scarlet, set it up for scarlet, get it ready for staging or production on their servers, or when `scarlet check` or `scarlet init` reports a failure.
---

# Making a project work with scarlet

scarlet builds a Docker image for every commit on main, tags it with the commit SHA, and deploys that exact image to staging or production on the team's servers. It never rebuilds when promoting, so the image has to work unchanged in every environment.

Your job is to change this repo until its image meets scarlet's contract, and to prove it with `scarlet check`. You change the repo. scarlet's app config is stored on the server and the user writes it with `scarlet init`, so never edit it yourself.

## The contract

An image works with scarlet when it:

1. **Listens on the app's port, on all interfaces.** scarlet sets `PORT` to the app's configured port and routes traffic there. Reading `PORT` from the environment is the most robust option. Binding only to `127.0.0.1` makes the app unreachable.
2. **Answers the health path with 2xx or 3xx** once it's ready. A cheap route like `/health` that doesn't call slow external services is best.
3. **Stops on SIGTERM within 10 seconds.** The old container is stopped after traffic switches. Use an exec-form `CMD ["node", "dist/index.js"]` so the server is PID 1 and receives the signal. Shell-form CMD (`CMD node x.js`) and `npm start` wrappers swallow it.
4. **Keeps nothing on its own disk.** Each deploy starts a fresh container. Anything that must survive a deploy (SQLite files, uploads) goes in a declared volume.
5. **Runs migrations through the release command, not at startup.** The release command runs once per deploy, before traffic switches, and stops the deploy if it fails.
6. **Is the same image in staging and production.** Anything that differs per environment (URLs, secrets, feature flags) is read from env vars at runtime. Nothing environment-specific is baked in at build time.
7. **Is a production build.** Dev servers and file watchers (`vite`, `next dev`, `nodemon`, `tsx watch`, `npm run dev`, `--reload`) fail the check even when they appear to work.

## The loop

1. **Read before changing anything:** the Dockerfile, `.dockerignore`, the package or build manifest, any compose file, `.env.example`, and the server entry point. Compose files often reveal what the app really needs (volumes, env vars, health checks) that the Dockerfile doesn't.
2. **Make sure there's an env file to test with.** If `staging.env` doesn't exist, create it from `.env.example` with values that work locally. Generate real secrets (`openssl rand -base64 32`), never placeholders. Ask the user for third-party credentials you can't generate (OAuth client IDs, API keys); a dummy value is fine for the check if the app only validates the format. Before writing any secret, confirm the file is git-ignored (`git check-ignore staging.env`). If it isn't, add `*.env` to `.gitignore`.
3. **Run the check:**
   ```sh
   scarlet check --json
   ```
   It picks up `staging.env` on its own. Pass what you intend scarlet's config to be, so the check tests the setup that will really run:
   ```sh
   scarlet check --json --port 3000 --health /health \
     --volume data:/app/data --release 'npx prisma migrate deploy'
   ```
   In a repo that's already set up, the port, health path, volumes, release command and domain come from the server; flags override them.
4. **Fix the first failure, then run the check again.** Each entry has an `id`, a `status` (`pass`, `fail`, `warn`, `skip`), a `message` and a `hint`. Fix the cause, not the symptom: don't point the health check at `/` to dodge a broken `/health`, and don't change the port flag to match a hardcoded port when the app should read `PORT`. Treat `warn` as something to resolve or explain to the user.
5. **Repeat until `"ok": true`.** If the same check still fails after three real attempts, stop and tell the user what you tried and what you think is wrong.

The check builds with the local Docker daemon. If it reports that Docker isn't running, ask the user to start it.

## What each check means

| id | Fails when | Usual fix |
|---|---|---|
| `dev-server` | CMD runs a dev server or file watcher (including via an npm script) | Build in the image and run the production server (see the recipes) |
| `state` | A SQLite URL in the env file, or a Dockerfile `VOLUME`, points outside the declared volumes | Keep data in one absolute directory and declare it as a volume |
| `migrations` | The repo has migrations but no release command | Set a release command; the runtime image must contain the tool and the migration files |
| `build-env` (warn) | A `VITE_*`, `NEXT_PUBLIC_*`, `REACT_APP_*`… URL is baked into the image | Call the API at a same-origin path such as `/api` and use a path route |
| `env-file` (warn) | No env file was given | Create `staging.env` |
| `build` | `docker build` fails | Fix the Dockerfile, and check `.dockerignore` isn't excluding something the build needs |
| `release` | The release command exits non-zero | Usually the tool or its files aren't in the runtime image |
| `boot` | The container exits during startup | Read the logs in `message`; usually a missing or invalid env var |
| `port` | Nothing listens on PORT, it listens on another port, or only on localhost | Read `PORT`, and bind `0.0.0.0` |
| `health` | The health path never returns 2xx/3xx within 60s | Add or fix the health route, or whatever is slow at startup |
| `host` | A request with the app's domain in the `Host` header is rejected | Accept any host (Caddy in front only forwards real domains). Vite's `allowedHosts` error means a dev server is running |
| `sigterm` | The container takes more than 10s to stop | Exec-form CMD; close the server on SIGTERM |

## scarlet features you can rely on

Ask the user to set these in `scarlet init` (it suggests the first two):

- **Volumes**, `name:/path`: named Docker volumes mounted into every container of the app, with a separate copy per environment. Named volumes start with the image's content and ownership at that path, so create the directory in the Dockerfile and `chown` it to the runtime user.
- **Release command**: runs once per deploy in a one-off container of the new image, with `/bin/sh -c`, the environment's env file and the volumes, before the new version gets traffic. While it runs, the old version is still serving, so migrations must be backward compatible with it.
- **Path routes**: an environment can own one path on a domain (e.g. `staging.example.com/api`), optionally stripping the prefix before forwarding. A frontend and its API on the same origin need no CORS, and cookies work as first-party.

## Recipes

**Static SPA (Vite, CRA, Vue, Svelte).** Use a multi-stage build: run `npm ci && npm run build` in a Node stage, then serve the output from Caddy:

```dockerfile
FROM caddy:2-alpine
COPY --from=build /app/dist /srv
CMD ["caddy", "run", "--config", "/etc/caddy/Caddyfile", "--adapter", "caddyfile"]
```
with a Caddyfile that listens on `:{$PORT}`, has `root * /srv`, `try_files {path} /index.html` and `file_server`. Call the API at the relative `/api` and have it routed at `<frontend-domain>/api` with the prefix stripped. If the API path is a build-time env var, set it to `/api` in the Dockerfile rather than a full URL.

**Next.js.** Set `output: "standalone"` in the Next config. In the runtime stage copy `.next/standalone`, `.next/static` (to `.next/static`) and `public`, then `CMD ["node", "server.js"]`. Next reads `PORT` and `HOSTNAME`; set `ENV HOSTNAME=0.0.0.0`.

**Node API.** Use a build stage, then a runtime stage with `npm ci --omit=dev` and the built output, and `CMD ["node", "dist/index.js"]`. Listen on `process.env.PORT` and don't pass a host, or pass `0.0.0.0`.

**Prisma.** The runtime image needs `prisma/schema.prisma`, `prisma/migrations`, any `prisma.config.ts`, and the `prisma` CLI (move it to `dependencies`, or copy `node_modules/prisma` and `node_modules/.bin/prisma` from the build stage). Use release `npx prisma migrate deploy`. Never `migrate dev`, and never in CMD.

**SQLite.** Keep the database in its own directory (e.g. `/app/data`) that the runtime user owns (`RUN mkdir -p /app/data && chown node:node /app/data` before `USER node`). Set `DATABASE_URL=file:/app/data/app.db`, an absolute path, and use volume `data:/app/data`. SQLite allows one writer, so don't scale the app beyond one container.

**Python.** Run gunicorn or uvicorn without `--reload`, bound to `0.0.0.0:$PORT`, using shell-form only through `exec`: `CMD ["sh", "-c", "exec gunicorn app:app -b 0.0.0.0:$PORT"]`. Django: release `python manage.py migrate`.

## Boundaries

- Never commit env files or print secret values in replies.
- Change application code only where deploying needs it (the port, the host binding, a health route, the API base URL), keep those changes small, and point them out.
- Don't edit `.github/workflows/scarlet.yml` or anything on the server.
- Don't push or deploy. The user reviews your changes; `scarlet init` commits the workflow and pushes.

## When the check passes

Tell the user:

1. What you changed and why scarlet needed each change.
2. The values to enter in `scarlet init`: port, health path, volumes, release command, and the domain (plus path, if any) for staging and production.
3. What's left for them to do by hand: DNS records for the domains, OAuth redirect URIs for the new domains, and a `production.env` with production values (never copied from staging).
