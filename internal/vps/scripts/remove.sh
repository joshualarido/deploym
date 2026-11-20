# Removes an app: containers, Caddy sites, config, env files and history.
# Vars: ROOT APP IMAGE
ids="$(docker ps -aq --filter "label=scarlet.app=$APP")"
if [ -n "$ids" ]; then
  echo "==> Removing containers"
  docker rm -f $ids >/dev/null
fi
if ls "$ROOT/caddy/sites/$APP."*.caddy >/dev/null 2>&1; then
  echo "==> Removing Caddy routes"
  rm -f "$ROOT/caddy/sites/$APP."*.caddy
  docker exec scarlet-caddy caddy reload --config /etc/caddy/Caddyfile --adapter caddyfile >/dev/null 2>&1 || true
fi
echo "==> Removing $ROOT/apps/$APP"
rm -rf "$ROOT/apps/$APP"
imgs="$(docker images "$IMAGE" -q | sort -u)"
if [ -n "$imgs" ]; then docker rmi -f $imgs >/dev/null 2>&1 || true; fi
echo "==> Removed $APP"
