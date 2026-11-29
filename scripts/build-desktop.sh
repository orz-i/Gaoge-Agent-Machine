#!/bin/sh
set -eu

# Build a dedicated desktop guest image without changing the ordinary guest.
tag=${1:-gaoge-agent-machine:desktop-dev}
base=${GAM_DESKTOP_BASE:-node:24-bookworm-slim}
arch=${GAM_DESKTOP_ARCH:-$(go env GOARCH)}
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -f "$tmp/gam"; rmdir "$tmp"' EXIT HUP INT TERM
cd "$root"
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -o "$tmp/gam" ./cmd/gam
docker build --platform "linux/$arch" --build-arg "BASE_IMAGE=$base" -f "$root/Dockerfile.desktop" -t "$tag" "$tmp"
