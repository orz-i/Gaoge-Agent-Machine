#!/bin/sh
set -eu

# Build a dedicated desktop guest image without changing the ordinary guest.
tag=${1:-gaoge-agent-machine:desktop-dev}
base=${GAM_DESKTOP_BASE:-node:24-bookworm-slim}
root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
GOTOOLCHAIN=$(awk '$1 == "toolchain" { print $2; exit }' "$root/go.mod")
: "${GOTOOLCHAIN:?go.mod must declare an exact Go toolchain}"
export GOTOOLCHAIN
arch=${GAM_DESKTOP_ARCH:-$(go env GOARCH)}
tmp=$(mktemp -d)
trap 'rm -f "$tmp/gam"; rmdir "$tmp"' EXIT HUP INT TERM
cd "$root"
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -o "$tmp/gam" ./cmd/gam
docker build --platform "linux/$arch" --build-arg "BASE_IMAGE=$base" -f "$root/Dockerfile.desktop" -t "$tag" "$tmp"
