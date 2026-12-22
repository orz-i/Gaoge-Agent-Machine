#!/bin/sh
set -eu

# Local portable Windows build. No GUI/service/system dependency installation.
root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
workbench="$root/workbench"
go_version=$(go env GOVERSION)
if ! printf '%s\n' "$go_version" | awk -F. '$1 == "go1" && ($2 > 27 || ($2 == 27 && $3 >= 3)) { ok = 1 } END { exit !ok }'; then
  echo "GAM workbench requires Go 1.27.3 or newer; found $go_version" >&2
  exit 1
fi
arch=${1:-amd64}
case "$arch" in amd64 | arm64) ;; *)
  echo 'architecture must be amd64 or arm64' >&2
  exit 1
  ;;
esac
cd "$workbench"
go run ./cmd/portable -stage -arch "$arch"
go run github.com/egoist/mygo/cmd/mygo@v1.0.0-beta.9 build -platform "windows/$arch" -skip-installer -o bin/portable
go run ./cmd/portable -arch "$arch"
