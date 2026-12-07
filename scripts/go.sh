#!/bin/sh
# Run go inside the dev container. Usage: scripts/go.sh <dir> <go args...>
set -e
ROOT=$(cd "$(dirname "$0")/.." && pwd)
DIR=$1; shift
exec docker run --rm -u "$(id -u):$(id -g)" -v "$ROOT":/src -v valrec-cache:/cache \
  -e GOPATH=/cache/go -e GOCACHE=/cache/build -e HOME=/tmp -e GOOS -e GOARCH -e CGO_ENABLED=0 \
  -w /src/$DIR valrec-dev go "$@"
