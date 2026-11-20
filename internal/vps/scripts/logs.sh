# Vars: ROOT APP ENV_NAME TAIL FOLLOW
C="$(docker ps -q --filter "label=scarlet.app=$APP" --filter "label=scarlet.env=$ENV_NAME" | head -1)"
if [ -z "$C" ]; then echo "!! No running container for $APP/$ENV_NAME" >&2; exit 1; fi
if [ "$FOLLOW" = "1" ]; then exec docker logs -f --tail "$TAIL" "$C"; fi
docker logs --tail "$TAIL" "$C"
