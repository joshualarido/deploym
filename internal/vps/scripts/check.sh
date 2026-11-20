# Prints key=value facts about the server. Vars: ROOT
if docker info >/dev/null 2>&1; then echo "docker=ok"
elif command -v docker >/dev/null 2>&1; then echo "docker=noaccess"
else echo "docker=missing"; fi
if [ -f "$ROOT/.version" ]; then echo "setup=ok"; else echo "setup=missing"; fi
if grep -q ghcr.io "$HOME/.docker/config.json" 2>/dev/null; then echo "ghcr=ok"; else echo "ghcr=missing"; fi
if docker ps --format '{{.Names}}' 2>/dev/null | grep -qx scarlet-caddy; then echo "caddy=ok"; else echo "caddy=missing"; fi
echo "arch=$(uname -m)"

# Which reverse proxy is configured / available.
if [ -f "$ROOT/proxy.conf" ]; then
  PROXY_MODE=""; CADDYFILE=""
  . "$ROOT/proxy.conf"
  echo "proxy=$PROXY_MODE"
fi
if command -v systemctl >/dev/null 2>&1 && systemctl is-active --quiet caddy 2>/dev/null; then
  echo "system_caddy=active"
  cf="$(systemctl show caddy -p ExecStart --value 2>/dev/null | grep -o -- '--config [^ ;]*' | head -1 | cut -d' ' -f2)"
  echo "caddyfile=${cf:-/etc/caddy/Caddyfile}"
  echo "caddy_version=$(caddy version 2>/dev/null | cut -d' ' -f1)"
  if grep -qF "import $ROOT/caddy/sites/*.caddy" "${cf:-/etc/caddy/Caddyfile}" 2>/dev/null; then
    echo "caddy_import=ok"
  fi
fi
other="$(docker ps --format '{{.Names}} {{.Image}}' 2>/dev/null | awk '$2 ~ /caddy/ && $1 != "scarlet-caddy" {print $1; exit}')"
if [ -n "$other" ]; then echo "docker_caddy=$other"; fi
if command -v ss >/dev/null 2>&1 && ss -ltnH 2>/dev/null | awk '{print $4}' | grep -Eq '[:.](80|443)$'; then
  echo "ports_busy=1"
fi
