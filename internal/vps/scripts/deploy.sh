# Deploys IMAGE:SHA as APP/ENV_NAME.
# Vars: ROOT APP ENV_NAME IMAGE SHA PORT DOMAIN HOST_PORT HEALTH ACTOR MESSAGE
# Exit codes: 0 ok, 1 failed (previous version kept), 3 image not found,
#             4 another deploy of this app/env is in progress.
step() { echo "==> $*"; }

NAME="scarlet-$APP-$ENV_NAME"
NEW="$NAME-$(date +%s)"
APPDIR="$ROOT/apps/$APP"
ENVFILE="$APPDIR/$ENV_NAME.env"
mkdir -p "$APPDIR"
if [ ! -f "$ENVFILE" ]; then touch "$ENVFILE"; chmod 600 "$ENVFILE"; fi

# One deploy per app/env at a time (released automatically when we exit).
LOCK="$APPDIR/.$ENV_NAME.lock"
exec 9>>"$LOCK"
if command -v flock >/dev/null 2>&1; then
  if ! flock -n 9; then
    echo "!! $(cat "$LOCK.who" 2>/dev/null || echo someone) is deploying $APP/$ENV_NAME right now. Try again shortly." >&2
    exit 4
  fi
  echo "$ACTOR" > "$LOCK.who"
fi

if [ -n "$DOMAIN" ] && [ "$PROXY_MODE" = "none" ]; then
  echo "!! $ENV_NAME has a domain, but this server has no reverse proxy. Run \`scarlet server setup\` or use a host_port." >&2
  exit 1
fi

# Pick an unused local port in 20000-29999 (system Caddy proxies to it).
pick_port() {
  local used p
  used="$( { ss -ltnH 2>/dev/null | awk '{print $4}' | sed 's/.*://'; docker ps -a --format '{{.Label "scarlet.local_port"}}'; } | sort -u)"
  for _ in $(seq 1 100); do
    p=$(( 20000 + RANDOM % 10000 ))
    if ! echo "$used" | grep -qx "$p"; then echo "$p"; return 0; fi
  done
  return 1
}

step "Pulling $IMAGE:${SHA:0:7}"
if ! docker pull -q "$IMAGE:$SHA" >/dev/null; then
  echo "!! Image $IMAGE:${SHA:0:7} not found. Build still running, failed, or expired by retention?" >&2
  exit 3
fi

OLD="$(docker ps -aq --filter "label=scarlet.app=$APP" --filter "label=scarlet.env=$ENV_NAME")"

PUBLISH=()
LOCAL_PORT=""      # where the health check (and a system Caddy) reach the app
UPSTREAM=""        # what the Caddy route points at
STOPPED_OLD=""
if [ -n "$HOST_PORT" ] && [ "$HOST_PORT" != "0" ]; then
  PUBLISH=(-p "$HOST_PORT:$PORT")
  LOCAL_PORT="$HOST_PORT"
  if [ -n "$OLD" ]; then
    step "Stopping previous container (port $HOST_PORT can only be bound once)"
    docker stop $OLD >/dev/null
    STOPPED_OLD=1
  fi
elif [ "$PROXY_MODE" = "system" ]; then
  if ! LOCAL_PORT="$(pick_port)"; then echo "!! No free port in 20000-29999" >&2; exit 1; fi
  PUBLISH=(-p "127.0.0.1:$LOCAL_PORT:$PORT")
  UPSTREAM="127.0.0.1:$LOCAL_PORT"
else
  UPSTREAM="$NEW:$PORT"
fi

restore_old() {
  if [ -n "$STOPPED_OLD" ]; then docker start $OLD >/dev/null 2>&1 || true; fi
}

abort() {
  echo "!! $1" >&2
  echo "--- last logs from new container ---" >&2
  docker logs --tail 40 "$NEW" 2>&1 | sed 's/^/   /' >&2 || true
  docker rm -f "$NEW" >/dev/null 2>&1 || true
  restore_old
  echo "!! Deploy aborted; previous version is still running." >&2
  exit 1
}

step "Starting $NEW"
if ! docker run -d --name "$NEW" --network scarlet --restart unless-stopped \
  --env-file "$ENVFILE" -e PORT="$PORT" \
  --label scarlet.app="$APP" --label scarlet.env="$ENV_NAME" --label scarlet.sha="$SHA" \
  --label scarlet.domain="$DOMAIN" --label scarlet.host_port="$HOST_PORT" --label scarlet.local_port="$LOCAL_PORT" \
  --label scarlet.deployed_at="$(date -u +%Y-%m-%dT%H:%M:%SZ)" --label scarlet.deployed_by="$ACTOR" --label scarlet.message="$MESSAGE" \
  ${PUBLISH[@]+"${PUBLISH[@]}"} "$IMAGE:$SHA" >/dev/null; then
  docker rm -f "$NEW" >/dev/null 2>&1 || true
  restore_old
  echo "!! docker run failed" >&2
  exit 1
fi

probe() {
  if [ -n "$LOCAL_PORT" ]; then
    local hurl="http://127.0.0.1:$LOCAL_PORT$HEALTH"
    if command -v curl >/dev/null 2>&1; then curl -fsS -o /dev/null -m 3 "$hurl"; return; fi
    if command -v wget >/dev/null 2>&1; then wget -q -O /dev/null -T 3 "$hurl"; return; fi
  fi
  local url="http://$NEW:$PORT$HEALTH"
  if docker ps --format '{{.Names}}' | grep -qx scarlet-caddy; then
    docker exec scarlet-caddy wget -q -O /dev/null -T 3 "$url"
  else
    docker run --rm --network scarlet busybox:1.36 wget -q -O /dev/null -T 3 "$url"
  fi
}

if [ -n "$HEALTH" ]; then step "Waiting for health check on $HEALTH"; else step "Waiting for container to stay up"; fi
healthy=""
for i in $(seq 1 30); do
  sleep 2
  st="$(docker inspect -f '{{.State.Running}} {{.RestartCount}}' "$NEW" 2>/dev/null || echo "false 0")"
  if [ "${st%% *}" != "true" ]; then abort "Container exited during startup"; fi
  if [ "${st##* }" != "0" ]; then abort "Container is crash-looping (restarted ${st##* }x)"; fi
  if [ -z "$HEALTH" ]; then
    if [ "$i" -ge 3 ]; then healthy=1; break; fi
  elif probe >/dev/null 2>&1; then
    healthy=1; break
  fi
done
if [ -z "$healthy" ]; then abort "Health check failed after 60s: GET $HEALTH on port $PORT"; fi

if [ -n "$DOMAIN" ]; then
  SITE="$ROOT/caddy/sites/$APP.$ENV_NAME.caddy"  # app names have no dots, so this is unambiguous
  if [ -f "$SITE" ]; then cp "$SITE" "$SITE.bak"; fi
  printf '# Managed by scarlet: %s/%s\n%s {\n\treverse_proxy %s\n}\n' "$APP" "$ENV_NAME" "$DOMAIN" "$UPSTREAM" > "$SITE"
  chmod 644 "$SITE"
  step "Switching $DOMAIN to new container"
  if ! out="$(caddy_reload)"; then
    if [ -f "$SITE.bak" ]; then mv "$SITE.bak" "$SITE"; else rm -f "$SITE"; fi
    echo "$out" | tail -5 | sed 's/^/   /' >&2
    abort "Caddy rejected the new config, so it kept serving the old one"
  fi
  rm -f "$SITE.bak"
fi

if [ -n "$OLD" ]; then
  step "Removing previous container"
  docker stop -t 10 $OLD >/dev/null 2>&1 || true
  docker rm -f $OLD >/dev/null 2>&1 || true
fi

printf '%s\t%s\t%s\t%s\t%s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$ENV_NAME" "$SHA" "$ACTOR" "$MESSAGE" >> "$APPDIR/history.log"

# Keep the 3 newest images of this app (≈ staging, production, one previous) plus anything in use.
INUSE="$(docker ps -a --format '{{.Image}}')"
docker images "$IMAGE" --format '{{.Repository}}:{{.Tag}}' | awk 'NR>3' | while read -r img; do
  echo "$INUSE" | grep -qxF "$img" || docker rmi "$img" >/dev/null 2>&1 || true
done

step "Deployed ${SHA:0:7} to $ENV_NAME"
