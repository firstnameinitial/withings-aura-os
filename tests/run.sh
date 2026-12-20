#!/bin/sh
set -eu
ROOT=$(cd "$(dirname "$0")/.." && pwd)

echo "==> Shell syntax checks"
for f in "$ROOT"/image/*.sh "$ROOT"/image/overlay/etc/init.d/* "$ROOT"/image/overlay/usr/libexec/aura-airplay \
         "$ROOT"/kernel/*.sh "$ROOT"/install/*.sh "$ROOT"/legacy/*.sh "$ROOT"/tests/run.sh; do
  sh -n "$f"
done

echo "==> Go unit tests"
if command -v go >/dev/null 2>&1; then
  (cd "$ROOT/agent" && go test -v ./...)
elif command -v docker >/dev/null 2>&1; then
  docker run --rm -v "$ROOT/agent:/src" -w /src golang:1.23 go test -v ./...
else
  echo "need go or docker to run Go tests" >&2
  exit 1
fi
