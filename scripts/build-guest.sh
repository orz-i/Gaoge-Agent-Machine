#!/bin/sh
set -eu

# Build a guest binary for the selected Docker architecture without pulling a
# Go toolchain image. Docker daemon selection follows the caller's Docker CLI.
tag=${1:-gaoge-agent-machine:dev}
base=${GAM_GUEST_BASE:-debian:bookworm-slim}
root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
GOTOOLCHAIN=$(awk '$1 == "toolchain" { print $2; exit }' "$root/go.mod")
: "${GOTOOLCHAIN:?go.mod must declare an exact Go toolchain}"
export GOTOOLCHAIN
arch=${GAM_GUEST_ARCH:-$(go env GOARCH)}
tmp=$(mktemp -d)
trap 'rm -f "$tmp/gam"; rmdir "$tmp"' EXIT HUP INT TERM
cd "$root"
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -o "$tmp/gam" ./cmd/gam
docker build --platform "linux/$arch" --build-arg "BASE_IMAGE=$base" -f "$root/Dockerfile.guest" -t "$tag" "$tmp"
