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

# Disk & memory health for `scarlet doctor`.
df_path="/"
if [ -d "$ROOT" ]; then df_path="$ROOT"; fi
df -Pk "$df_path" 2>/dev/null | awk 'NR==2 {
  pct = ($3 + $4 > 0) ? int(($3 * 100) / ($3 + $4) + 0.5) : 0
  printf "disk_pct=%d\ndisk_avail_kb=%s\ndisk_total_kb=%s\n", pct, $4, $2
}' || true
if [ -r /proc/meminfo ]; then
  awk '
    /^MemTotal:/     { t=$2 }
    /^MemAvailable:/ { a=$2; has_a=1 }
    /^MemFree:/      { f=$2 }
    /^Buffers:/      { b=$2 }
    /^Cached:/       { c=$2 }
    END {
      if (!has_a) a = f + b + c
      if (t > 0) printf "mem_pct=%d\nmem_total_kb=%.0f\n", int(((t - a) * 100) / t + 0.5), t
    }
  ' /proc/meminfo || true
fi
