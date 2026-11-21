# Appended to status.sh for detailed per-server stats: OS info, Docker
# disk breakdown, and any separate mount hosting Docker's data root.
hn="$(hostname 2>/dev/null || true)"
os=""
if [ -r /etc/os-release ]; then
  os="$(awk -F= '/^PRETTY_NAME=/ { gsub(/^"|"$/, "", $2); print $2; exit }' /etc/os-release 2>/dev/null || true)"
fi
kern="$(uname -r 2>/dev/null || true)"
printf 'H\tsys\t%s\t%s\t%s\n' "$hn" "$os" "$kern"

droot="$(docker info --format '{{.DockerRootDir}}' 2>/dev/null || true)"
if [ -n "$droot" ] && [ -d "$droot" ]; then
  df -Pk "$droot" 2>/dev/null | awk 'NR==2 { printf "H\tdisk\t%s\t%s\t%s\t%s\n", $3, $2, $4, $6 }' || true
fi

docker system df --format 'D	{{.Type}}	{{.TotalCount}}	{{.Active}}	{{.Size}}	{{.Reclaimable}}' 2>/dev/null || true
