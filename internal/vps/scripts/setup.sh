# Bootstraps a server for scarlet: Docker, the shared network, the proxy.
# Vars: ROOT ACME_EMAIL PROXY_MODE (scarlet|system|none) CADDYFILE
SUDO=""
if [ "$(id -u)" -ne 0 ]; then SUDO="sudo"; fi
ME="$(id -un)"

echo "==> Checking Docker"
if ! command -v docker >/dev/null 2>&1; then
  echo "==> Installing Docker via get.docker.com"
  curl -fsSL https://get.docker.com | $SUDO sh
fi

DOCKER="docker"
if ! docker info >/dev/null 2>&1; then
  DOCKER="$SUDO docker"
  if [ -n "$SUDO" ] && ! id -nG "$ME" | grep -qw docker; then
    echo "==> Adding $ME to the docker group"
    $SUDO usermod -aG docker "$ME"
  fi
fi

echo "==> Preparing $ROOT"
$SUDO mkdir -p "$ROOT/caddy/sites" "$ROOT/apps"
$SUDO chown -R "$ME":"$(id -gn)" "$ROOT"
# A system Caddy (running as its own user) must be able to read the routes.
chmod 755 "$ROOT" "$ROOT/caddy" "$ROOT/caddy/sites" "$ROOT/apps"

echo "==> Creating docker network 'scarlet'"
$DOCKER network inspect scarlet >/dev/null 2>&1 || $DOCKER network create scarlet >/dev/null

case "$PROXY_MODE" in
scarlet)
  if [ ! -f "$ROOT/caddy/Caddyfile" ]; then
    {
      if [ -n "$ACME_EMAIL" ]; then printf '{\n\temail %s\n}\n\n' "$ACME_EMAIL"; fi
      echo "# Managed by scarlet. One file per app/environment lives in sites/."
      echo "import /etc/caddy/sites/*.caddy"
    } > "$ROOT/caddy/Caddyfile"
  fi
  if $DOCKER ps -a --format '{{.Names}}' | grep -qx scarlet-caddy; then
    echo "==> Caddy already installed"
    $DOCKER start scarlet-caddy >/dev/null
  else
    echo "==> Starting Caddy (reverse proxy + automatic HTTPS)"
    $DOCKER run -d --name scarlet-caddy --restart unless-stopped --network scarlet \
      -p 80:80 -p 443:443 -p 443:443/udp \
      -v "$ROOT/caddy":/etc/caddy \
      -v scarlet_caddy_data:/data -v scarlet_caddy_config:/config \
      caddy:2 >/dev/null
  fi
  ;;

system)
  LINE="import $ROOT/caddy/sites/*.caddy"
  if grep -qF "$LINE" "$CADDYFILE"; then
    echo "==> $CADDYFILE already imports scarlet's routes"
  else
    echo "==> Adding scarlet's routes to $CADDYFILE (backup: $CADDYFILE.bak-scarlet)"
    $SUDO cp -p "$CADDYFILE" "$CADDYFILE.bak-scarlet"
    printf '\n# Routes for apps deployed with scarlet (one file per app/environment).\n%s\n' "$LINE" \
      | $SUDO tee -a "$CADDYFILE" >/dev/null
    if ! out="$(caddy validate --config "$CADDYFILE" --adapter caddyfile 2>&1)"; then
      $SUDO cp -p "$CADDYFILE.bak-scarlet" "$CADDYFILE"
      echo "$out" | tail -5
      echo "!! The updated Caddyfile didn't validate, so your original was restored. Nothing changed."
      exit 1
    fi
  fi
  echo "==> Reloading Caddy"
  if ! out="$(caddy reload --config "$CADDYFILE" --adapter caddyfile 2>&1)"; then
    echo "$out" | tail -5
    echo "!! Caddy reload failed; it keeps serving its previous config."
    echo "!! scarlet reloads Caddy as $ME through its admin API (localhost:2019), so that has to be enabled."
    exit 1
  fi
  ;;

none)
  echo "==> No reverse proxy: environments will be served on host ports"
  ;;
esac

printf 'PROXY_MODE=%s\nCADDYFILE=%s\n' "$PROXY_MODE" "$CADDYFILE" > "$ROOT/proxy.conf"
echo "1" > "$ROOT/.version"
echo "==> Server ready"
