# Lists scarlet containers (C lines), optional stats (S lines),
# host CPU/RAM/disk stats (H lines when APP is empty) and,
# with ALL=1, every other container on the box (O lines).
# Vars: ROOT APP (empty = all apps) STATS ALL
cpu1=""
if [ -z "$APP" ] && [ "$STATS" = "1" ] && [ -r /proc/stat ]; then
  cpu1="$(awk '/^cpu / {print $2,$3,$4,$5,$6,$7,$8,$9}' /proc/stat)"
fi
FILTER="label=scarlet.app"
if [ -n "$APP" ]; then FILTER="label=scarlet.app=$APP"; fi
docker ps -a --filter "$FILTER" --format \
  'C	{{.Label "scarlet.app"}}	{{.Label "scarlet.env"}}	{{.Label "scarlet.sha"}}	{{.State}}	{{.Status}}	{{.Label "scarlet.domain"}}	{{.Label "scarlet.host_port"}}	{{.Label "scarlet.deployed_at"}}	{{.Label "scarlet.deployed_by"}}	{{.Names}}	{{.Label "scarlet.message"}}'
ran_stats=""
if [ "$STATS" = "1" ]; then
  ids="$(docker ps -q --filter "$FILTER")"
  if [ "$ALL" = "1" ]; then ids="$(docker ps -q)"; fi
  if [ -n "$ids" ]; then
    docker stats --no-stream --format 'S	{{.Name}}	{{.CPUPerc}}	{{.MemUsage}}' $ids
    ran_stats=1
  fi
fi
if [ "$ALL" = "1" ]; then
  docker ps -a --format 'O	{{.Names}}	{{.Image}}	{{.State}}	{{.Status}}	{{.Ports}}	{{.Label "scarlet.app"}}'
fi
if [ -z "$APP" ]; then
  if [ -r /proc/meminfo ]; then
    awk '
      /^MemTotal:/     { t=$2 }
      /^MemAvailable:/ { a=$2; has_a=1 }
      /^MemFree:/      { f=$2 }
      /^Buffers:/      { b=$2 }
      /^Cached:/       { c=$2 }
      /^SwapTotal:/    { st=$2 }
      /^SwapFree:/     { sf=$2 }
      END {
        if (!has_a) a = f + b + c
        u = (t > a) ? (t - a) : 0
        su = (st > sf) ? (st - sf) : 0
        if (t > 0) printf "H\tmem\t%.0f\t%.0f\t%.0f\t%.0f\n", u, t, su, st
      }
    ' /proc/meminfo || true
  fi
  df_path="/"
  if [ -d "$ROOT" ]; then df_path="$ROOT"; fi
  df -Pk "$df_path" 2>/dev/null | awk 'NR==2 { printf "H\tdisk\t%s\t%s\t%s\t%s\n", $3, $2, $4, $6 }' || true
  cores="$(nproc 2>/dev/null || grep -c '^processor' /proc/cpuinfo 2>/dev/null || echo 0)"
  load="$(awk '{print $1 "\t" $2 "\t" $3}' /proc/loadavg 2>/dev/null || true)"
  up="$(awk '{print int($1)}' /proc/uptime 2>/dev/null || echo 0)"
  arch="$(uname -m 2>/dev/null || true)"
  if [ -n "$load" ]; then
    printf 'H\tcpu\t%s\t%s\t%s\t%s\n' "$cores" "$load" "${up:-0}" "$arch"
  fi
  if [ -n "$cpu1" ] && [ -r /proc/stat ]; then
    if [ -z "$ran_stats" ]; then sleep 0.25; fi
    cpu2="$(awk '/^cpu / {print $2,$3,$4,$5,$6,$7,$8,$9}' /proc/stat)"
    awk -v a="$cpu1" -v b="$cpu2" 'BEGIN {
      na=split(a, x); nb=split(b, y)
      for (i=1; i<=na; i++) { t1+=x[i]; t2+=y[i] }
      idle1 = x[4] + x[5]; idle2 = y[4] + y[5]
      dt = t2 - t1; di = idle2 - idle1
      if (dt > 0) printf "H\tcpupct\t%.1f\n", (dt - di) * 100.0 / dt
    }' || true
  fi
fi
