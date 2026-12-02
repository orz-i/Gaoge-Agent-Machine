#!/bin/sh
set -eu
root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
GOTOOLCHAIN=$(awk '$1 == "toolchain" { print $2; exit }' "$root/go.mod")
: "${GOTOOLCHAIN:?go.mod must declare an exact Go toolchain}"
export GOTOOLCHAIN
cd "$root"
version=$(go run ./cmd/gam version)
out="${1:-dist/v$version}"
# Never overwrite an existing artifact directory.
mkdir -p "$(dirname "$out")"
mkdir "$out"
for target in darwin/arm64 darwin/amd64 linux/arm64 linux/amd64 windows/amd64 windows/arm64; do
  os=${target%/*}
  arch=${target#*/}
  ext=
  if [ "$os" = windows ]; then ext=.exe; fi
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -o "$out/gam-$os-$arch$ext" ./cmd/gam
done
(
  cd "$out"
  go version -m gam-* >BUILDINFO.txt
  if command -v sha256sum >/dev/null 2>&1; then sha256sum gam-*; else shasum -a 256 gam-*; fi >SHA256SUMS
)
printf 'Built %s\n' "$out"
