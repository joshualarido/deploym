# Lists scarlet containers (C lines), optional stats (S lines) and,
# with ALL=1, every other container on the box (O lines).
# Vars: ROOT APP (empty = all apps) STATS ALL
FILTER="label=scarlet.app"
if [ -n "$APP" ]; then FILTER="label=scarlet.app=$APP"; fi
docker ps -a --filter "$FILTER" --format \
  'C	{{.Label "scarlet.app"}}	{{.Label "scarlet.env"}}	{{.Label "scarlet.sha"}}	{{.State}}	{{.Status}}	{{.Label "scarlet.domain"}}	{{.Label "scarlet.host_port"}}	{{.Label "scarlet.deployed_at"}}	{{.Label "scarlet.deployed_by"}}	{{.Names}}	{{.Label "scarlet.message"}}'
if [ "$STATS" = "1" ]; then
  ids="$(docker ps -q --filter "$FILTER")"
  if [ "$ALL" = "1" ]; then ids="$(docker ps -q)"; fi
  if [ -n "$ids" ]; then
    docker stats --no-stream --format 'S	{{.Name}}	{{.CPUPerc}}	{{.MemUsage}}' $ids
  fi
fi
if [ "$ALL" = "1" ]; then
  docker ps -a --format 'O	{{.Names}}	{{.Image}}	{{.State}}	{{.Status}}	{{.Ports}}	{{.Label "scarlet.app"}}'
fi
