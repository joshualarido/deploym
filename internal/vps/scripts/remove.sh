# Removes an app: containers, Caddy sites, config, env files and history.
# Vars: ROOT APP IMAGE
ids="$(docker ps -aq --filter "label=scarlet.app=$APP")"
if [ -n "$ids" ]; then
  echo "==> Removing containers"
  docker rm -f $ids >/dev/null
fi
if compgen -G "$ROUTES/$APP.*.route" >/dev/null || compgen -G "$SITES/$APP.*.caddy" >/dev/null; then
  echo "==> Removing Caddy routes"
  rm -f "$ROUTES/$APP."*.route "$SITES/$APP."*.caddy
  routes_apply >/dev/null || echo "!! Caddy reload failed; the old routes stay live until the next reload" >&2
fi
echo "==> Removing $ROOT/apps/$APP"
rm -rf "$ROOT/apps/$APP"
imgs="$(docker images "$IMAGE" -q | sort -u)"
if [ -n "$imgs" ]; then docker rmi -f $imgs >/dev/null 2>&1 || true; fi
vols="$(docker volume ls -q --filter "label=scarlet.app=$APP" 2>/dev/null || true)"
if [ -n "$vols" ]; then
  echo "==> Kept data volumes (delete them yourself if you're sure):"
  echo "$vols" | sed 's/^/    docker volume rm /'
fi
echo "==> Removed $APP"
