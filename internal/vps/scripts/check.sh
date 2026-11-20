# Prints key=value facts about the server. Vars: ROOT
if docker info >/dev/null 2>&1; then echo "docker=ok"
elif command -v docker >/dev/null 2>&1; then echo "docker=noaccess"
else echo "docker=missing"; fi
if [ -f "$ROOT/.version" ]; then echo "setup=ok"; else echo "setup=missing"; fi
if grep -q ghcr.io "$HOME/.docker/config.json" 2>/dev/null; then echo "ghcr=ok"; else echo "ghcr=missing"; fi
if docker ps --format '{{.Names}}' 2>/dev/null | grep -qx scarlet-caddy; then echo "caddy=ok"; else echo "caddy=missing"; fi
echo "arch=$(uname -m)"
