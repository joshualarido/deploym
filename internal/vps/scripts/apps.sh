# Prints every app.yaml on the server, framed by @@APP / @@END markers.
# Vars: ROOT
if [ ! -f "$ROOT/.version" ]; then echo "@@NOSETUP"; fi
for f in "$ROOT"/apps/*/app.yaml; do
  [ -f "$f" ] || continue
  echo "@@APP"
  cat "$f"
  echo
  echo "@@END"
done
