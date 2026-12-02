#!/bin/sh
# Real service, client, scoped Docker and Linux process acceptance.
set -eu
root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
cd "$root"
base=${GAM_DOCKER_IMAGE:-node:24-bookworm-slim}
volume_image=${GAM_DOCKER_VOLUME_IMAGE:-postgres:16-alpine}
export DOCKER_HOST="${GAM_DOCKER_HOST:-${DOCKER_HOST:-$(docker context inspect --format '{{.Endpoints.docker.Host}}')}}"
export GAM_DOCKER_HOST="$DOCKER_HOST" GAM_DOCKER_IMAGE="$base" GAM_DOCKER_VOLUME_IMAGE="$volume_image"
docker image inspect "$base" "$volume_image" >/dev/null
case $(docker info --format '{{.Architecture}}') in
  aarch64 | arm64) arch=arm64 ;;
  x86_64 | amd64) arch=amd64 ;;
  *)
    echo "unsupported Docker architecture" >&2
    exit 1
    ;;
esac
tmp=$(mktemp -d)
tag="gaoge-agent-machine:verify-v02-$(basename "$tmp" | tr '[:upper:]' '[:lower:]')"
cleanup() {
  docker image rm "$tag" >/dev/null 2>&1 || true
  rm -rf "$tmp"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
GAM_GUEST_BASE="$base" GAM_GUEST_ARCH="$arch" ./scripts/build-guest.sh "$tag"
export GAM_DOCKER_GUEST_IMAGE="$tag"
go build -trimpath -o "$tmp/gam" ./cmd/gam
export GAM_SERVER_BINARY="$tmp/gam"
go vet ./...
if [ -n "${GAM_QUALITY_REPORT_DIR:-}" ]; then
  go test -race -json -count=1 -timeout 150s ./... >"$GAM_QUALITY_REPORT_DIR/capabilities-tests.jsonl"
else
  go test -race -count=1 -timeout 150s ./...
fi
"$tmp/gam" version
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -o "$tmp/gam-linux" ./cmd/gam
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$tmp/integration.test" ./integration
# Match the package working directory used by go test, so checks for private
# files outside the repository resolve a dedicated, read-only fixture root.
mkdir -p "$tmp/repo/integration"
docker run --rm --network none --read-only --mount "type=bind,source=$tmp,target=/test,readonly" --tmpfs /tmp:rw,exec,size=128m \
  --workdir /test/repo/integration \
  -e GAM_SERVER_BINARY=/test/gam-linux "$base" /test/integration.test -test.v -test.timeout=90s
printf '\nv0.2 service acceptance PASS\n'
