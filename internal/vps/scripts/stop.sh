# Stops or starts APP/ENV_NAME's container. A stopped container is kept
# (with its env file, volumes and route), so start brings back the same
# commit without pulling or rebuilding. Docker leaves it stopped across
# reboots (--restart unless-stopped).
# Vars: ROOT APP ENV_NAME ACTION(stop|start)
# Exit codes: 0 ok, 1 failed, 4 a deploy of this app/env is in progress.
APPDIR="$ROOT/apps/$APP"
LOCK="$APPDIR/.$ENV_NAME.lock"
if [ -d "$APPDIR" ] && command -v flock >/dev/null 2>&1; then
  exec 9>>"$LOCK"
  if ! flock -n 9; then
    echo "!! $(cat "$LOCK.who" 2>/dev/null || echo someone) is deploying $APP/$ENV_NAME right now. Try again shortly." >&2
    exit 4
  fi
fi

ids="$(docker ps -aq --filter "label=scarlet.app=$APP" --filter "label=scarlet.env=$ENV_NAME")"
if [ -z "$ids" ]; then
  echo "!! Nothing deployed on $APP/$ENV_NAME" >&2
  exit 1
fi

case "$ACTION" in
  stop)
    running="$(docker ps -q --filter "label=scarlet.app=$APP" --filter "label=scarlet.env=$ENV_NAME")"
    if [ -z "$running" ]; then echo "==> $APP/$ENV_NAME is already stopped"; exit 0; fi
    echo "==> Stopping $APP/$ENV_NAME"
    docker stop -t 10 $running >/dev/null
    echo "==> Stopped. The container, env file and data volumes are kept; \`scarlet start\` brings it back."
    ;;
  start)
    # Newest container for this env (there is normally only one).
    c="$(docker ps -a --filter "label=scarlet.app=$APP" --filter "label=scarlet.env=$ENV_NAME" \
      --format '{{.Label "scarlet.deployed_at"}} {{.ID}}' | sort -r | head -1 | cut -d' ' -f2)"
    if [ "$(docker inspect -f '{{.State.Running}}' "$c")" = "true" ]; then
      echo "==> $APP/$ENV_NAME is already running"; exit 0
    fi
    echo "==> Starting $APP/$ENV_NAME"
    if ! docker start "$c" >/dev/null; then
      echo "!! docker start failed (is its host port taken?). Deploy a commit instead to recreate it." >&2
      exit 1
    fi
    sleep 3
    if [ "$(docker inspect -f '{{.State.Running}} {{.State.Restarting}}' "$c")" != "true false" ]; then
      echo "--- last logs ---" >&2
      docker logs --tail 40 "$c" 2>&1 | sed 's/^/   /' >&2 || true
      echo "!! The container exited or is restarting right after start" >&2
      exit 1
    fi
    echo "==> Running"
    ;;
  *)
    echo "!! unknown action $ACTION" >&2; exit 1 ;;
esac
