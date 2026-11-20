# Shared helpers, prepended to deploy/remove scripts.
#
# PROXY_MODE (from $ROOT/proxy.conf, written by setup):
#   scarlet  Caddy container installed by scarlet; routes to container names
#   system   the server's own Caddy (systemd); routes to 127.0.0.1:<port>
#   none     no reverse proxy; only host_port environments work
PROXY_MODE=scarlet
CADDYFILE=/etc/caddy/Caddyfile
if [ -f "$ROOT/proxy.conf" ]; then . "$ROOT/proxy.conf"; fi

# caddy_reload applies the current config. Caddy swaps configs atomically,
# so a failed reload leaves the previous config (and every site) serving.
caddy_reload() {
  case "$PROXY_MODE" in
    system)  caddy reload --config "$CADDYFILE" --adapter caddyfile 2>&1 ;;
    scarlet) docker exec scarlet-caddy caddy reload --config /etc/caddy/Caddyfile --adapter caddyfile 2>&1 ;;
    *)       echo "this server has no reverse proxy configured (run \`scarlet server setup\`)"; return 1 ;;
  esac
}
