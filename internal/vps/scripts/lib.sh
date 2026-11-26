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

# ---- routes ----
# Each app/environment with a domain has one route file,
# $ROOT/caddy/routes/<app>.<env>.route, holding one or more tab-separated lines
# (one per path prefix):
#   domain  path  strip(0|1)  upstream
# where path is "/" for the whole domain. routes_sync turns them into one
# Caddy site per domain (sites/_<domain>.caddy), so several apps can share a
# domain on different paths. App names can't start with "_", so these never
# clash with the per-app site files older versions wrote.
ROUTES="$ROOT/caddy/routes"
SITES="$ROOT/caddy/sites"

# routes_migrate converts per-app site files from older scarlet versions.
routes_migrate() {
  local f base dom up
  mkdir -p "$ROUTES"
  for f in "$SITES"/*.caddy; do
    [ -e "$f" ] || continue
    base="$(basename "$f" .caddy)"
    case "$base" in _*) continue ;; esac
    head -1 "$f" | grep -q '^# Managed by scarlet' || continue
    if [ ! -f "$ROUTES/$base.route" ]; then
      dom="$(awk 'NR==2 {print $1}' "$f")"
      up="$(awk '$1 == "reverse_proxy" {print $2; exit}' "$f")"
      if [ -n "$dom" ] && [ -n "$up" ]; then printf '%s\t/\t0\t%s\n' "$dom" "$up" > "$ROUTES/$base.route"; fi
    fi
    rm -f "$f"
  done
}

# route_owner prints which other app/env already serves domain+path.
route_owner() { # domain path own-key
  local f
  for f in "$ROUTES"/*.route; do
    [ -e "$f" ] || continue
    [ "$(basename "$f" .route)" = "$3" ] && continue
    if awk -F'\t' -v d="$1" -v p="$2" '$1 == d && $2 == p {found=1} END {exit !found}' "$f"; then
      basename "$f" .route
      return
    fi
  done
}

# routes_sync rewrites every per-domain site file from the route files.
routes_sync() {
  mkdir -p "$ROUTES" "$SITES"
  routes_migrate
  rm -f "$SITES"/_*.caddy
  local files=("$ROUTES"/*.route)
  [ -e "${files[0]}" ] || return 0
  # Longest path first; the whole-domain route ("/") goes last.
  awk -F'\t' 'NF >= 4 { n = ($2 == "/") ? 0 : length($2); print $1 "\t" n "\t" $2 "\t" $3 "\t" $4 }' "${files[@]}" \
    | LC_ALL=C sort -t "$(printf '\t')" -k1,1 -k2,2nr -k3,3 \
    | awk -F'\t' -v S="$SITES" '
      function finish() {
        if (cur == "") return
        if (!root) printf "\thandle {\n\t\trespond 404\n\t}\n" > file
        print "}" > file
        close(file)
      }
      $1 != cur {
        finish()
        cur = $1; root = 0; n = 0; split("", seen); file = S "/_" cur ".caddy"
        print "# Managed by scarlet: generated from caddy/routes, edits are overwritten." > file
        print cur " {" > file
      }
      {
        if ($3 in seen) next
        seen[$3] = 1
        if ($3 == "/") { root = 1; printf "\thandle {\n\t\treverse_proxy %s\n\t}\n", $5 > file; next }
        n++
        printf "\t@r%d path %s %s/*\n\thandle @r%d {\n", n, $3, $3, n > file
        if ($4 == "1") printf "\t\turi strip_prefix %s\n", $3 > file
        printf "\t\treverse_proxy %s\n\t}\n", $5 > file
      }
      END { finish() }'
  chmod 644 "$SITES"/_*.caddy 2>/dev/null || true
}

# routes_apply regenerates the sites and reloads Caddy.
routes_apply() { routes_sync && caddy_reload; }
