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

step "Pulling $IMAGE:${SHA:0:7}"
if ! docker pull -q "$IMAGE:$SHA" >/dev/null; then
  echo "!! Image $IMAGE:${SHA:0:7} not found. Build still running, failed, or expired by retention?" >&2
  exit 3
fi

OLD="$(docker ps -aq --filter "label=scarlet.app=$APP" --filter "label=scarlet.env=$ENV_NAME")"

PUBLISH=()
if [ -n "$HOST_PORT" ] && [ "$HOST_PORT" != "0" ]; then
  PUBLISH=(-p "$HOST_PORT:$PORT")
  if [ -n "$OLD" ]; then
    step "Stopping previous container (port $HOST_PORT can only be bound once)"
    docker stop $OLD >/dev/null
  fi
fi

restore_old() {
  if [ -n "$OLD" ] && [ ${#PUBLISH[@]} -gt 0 ]; then docker start $OLD >/dev/null 2>&1 || true; fi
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
  --label scarlet.domain="$DOMAIN" --label scarlet.host_port="$HOST_PORT" \
  --label scarlet.deployed_at="$(date -u +%Y-%m-%dT%H:%M:%SZ)" --label scarlet.deployed_by="$ACTOR" --label scarlet.message="$MESSAGE" \
  ${PUBLISH[@]+"${PUBLISH[@]}"} "$IMAGE:$SHA" >/dev/null; then
  docker rm -f "$NEW" >/dev/null 2>&1 || true
  restore_old
  echo "!! docker run failed" >&2
  exit 1
fi

probe() {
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
  printf '%s {\n\treverse_proxy %s:%s\n}\n' "$DOMAIN" "$NEW" "$PORT" > "$SITE"
  step "Switching $DOMAIN to new container"
  if ! out="$(docker exec scarlet-caddy caddy reload --config /etc/caddy/Caddyfile --adapter caddyfile 2>&1)"; then
    if [ -f "$SITE.bak" ]; then mv "$SITE.bak" "$SITE"; else rm -f "$SITE"; fi
    echo "$out" | tail -5 >&2
    abort "Caddy reload failed (is scarlet-caddy running? try \`scarlet server setup\`)"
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
