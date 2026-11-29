#!/bin/sh
set -eu

# Build a guest binary for the selected Docker architecture without pulling a
# Go toolchain image. Docker daemon selection follows the caller's Docker CLI.
tag=${1:-gaoge-agent-machine:dev}
base=${GAM_GUEST_BASE:-debian:bookworm-slim}
arch=${GAM_GUEST_ARCH:-$(go env GOARCH)}
root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
tmp=$(mktemp -d)
trap 'rm -f "$tmp/gam"; rmdir "$tmp"' EXIT HUP INT TERM
cd "$root"
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -o "$tmp/gam" ./cmd/gam
docker build --platform "linux/$arch" --build-arg "BASE_IMAGE=$base" -f "$root/Dockerfile.guest" -t "$tag" "$tmp"
