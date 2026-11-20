#!/usr/bin/env bash
# Cross-compiles scarlet into dist/ as scarlet_<os>_<arch>[.exe] plus checksums.txt.
# Usage: scripts/build-release.sh v0.1.0
set -euo pipefail
version="${1:?usage: $0 <version>}"
cd "$(dirname "$0")/.."
rm -rf dist && mkdir dist
for target in darwin/arm64 darwin/amd64 linux/amd64 linux/arm64 windows/amd64 windows/arm64; do
  os="${target%/*}" arch="${target#*/}"
  out="dist/scarlet_${os}_${arch}"
  [ "$os" = windows ] && out="$out.exe"
  echo "→ $out"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath \
    -ldflags "-s -w -X scarlet/internal/cli.Version=${version}" -o "$out" .
done
( cd dist && if command -v sha256sum >/dev/null; then sha256sum scarlet_*; else shasum -a 256 scarlet_*; fi > checksums.txt )
