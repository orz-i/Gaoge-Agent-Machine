#!/bin/sh
set -eu

# Build the independent MyGo workbench module. No dependencies are installed.
root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
desktop="$root/desktop"
go_version=$(go env GOVERSION)
if ! printf '%s\n' "$go_version" | awk -F. '$1 == "go1" && ($2 > 27 || ($2 == 27 && $3 >= 3)) { ok = 1 } END { exit !ok }'; then
  echo "GAM workbench requires Go 1.27.3 or newer; found $go_version" >&2
  exit 1
fi
mkdir -p "$desktop/bin"
echo "Building desktop module with $go_version (requires Go 1.27.3+)"
cd "$desktop"
go build -trimpath -o "$desktop/bin/gam-workbench" ./cmd/gam-workbench
