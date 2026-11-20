# Bootstraps a server for scarlet: Docker, the shared network, Caddy.
# Vars: ROOT, ACME_EMAIL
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

if [ ! -f "$ROOT/caddy/Caddyfile" ]; then
  {
    if [ -n "$ACME_EMAIL" ]; then printf '{\n\temail %s\n}\n\n' "$ACME_EMAIL"; fi
    echo "# Managed by scarlet. One file per app/environment lives in sites/."
    echo "import /etc/caddy/sites/*.caddy"
  } > "$ROOT/caddy/Caddyfile"
fi

echo "==> Creating docker network 'scarlet'"
$DOCKER network inspect scarlet >/dev/null 2>&1 || $DOCKER network create scarlet >/dev/null

if $DOCKER ps -a --format '{{.Names}}' | grep -qx scarlet-caddy; then
  echo "==> Caddy already installed"
  $DOCKER start scarlet-caddy >/dev/null
else
  busy=""
  if command -v ss >/dev/null 2>&1; then
    busy="$(ss -ltnH 2>/dev/null | awk '{print $4}' | grep -E '[:.](80|443)$' || true)"
  fi
  if [ -n "$busy" ]; then
    echo "!! Ports 80/443 are already in use (nginx? apache?). Skipping Caddy."
    echo "!! Domains won't work until those ports are free; host_port environments still will."
  else
    echo "==> Starting Caddy (reverse proxy + automatic HTTPS)"
    $DOCKER run -d --name scarlet-caddy --restart unless-stopped --network scarlet \
      -p 80:80 -p 443:443 -p 443:443/udp \
      -v "$ROOT/caddy":/etc/caddy \
      -v scarlet_caddy_data:/data -v scarlet_caddy_config:/config \
      caddy:2 >/dev/null
  fi
fi

echo "1" > "$ROOT/.version"
echo "==> Server ready"
