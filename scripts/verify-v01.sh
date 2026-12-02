#!/bin/sh
# Local v0.1 acceptance. Uses only uniquely named disposable resources.
set -eu
root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
cd "$root"
base=${GAM_DOCKER_IMAGE:-node:24-bookworm-slim}
volume_image=${GAM_DOCKER_VOLUME_IMAGE:-postgres:16-alpine}
export DOCKER_HOST="${GAM_DOCKER_HOST:-${DOCKER_HOST:-$(docker context inspect --format '{{.Endpoints.docker.Host}}')}}"
export GAM_DOCKER_HOST="$DOCKER_HOST"
export GAM_DOCKER_IMAGE="$base"
export GAM_DOCKER_VOLUME_IMAGE="$volume_image"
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
tag="gaoge-agent-machine:verify-$(basename "$tmp" | tr '[:upper:]' '[:lower:]')"
ws=
mid=
cleanup() {
  if test -n "$mid"; then
    "$tmp/gam" container stop --id "$mid" >/dev/null 2>&1 || true
    "$tmp/gam" container rm --id "$mid" >/dev/null 2>&1 || true
  fi
  if test -n "$ws"; then
    "$tmp/gam" container workspace-rm --workspace "$ws" >/dev/null 2>&1 || true
  fi
  docker image rm "$tag" >/dev/null 2>&1 || true
  rm -rf "$tmp"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
GAM_GUEST_BASE="$base" GAM_GUEST_ARCH="$arch" ./scripts/build-guest.sh "$tag"
export GAM_DOCKER_GUEST_IMAGE="$tag"
go vet ./...
go test -race -count=1 -timeout 120s ./...
go build -o "$tmp/gam" ./cmd/gam
"$tmp/gam" version
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$tmp/machine.test" ./machine
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$tmp/cli.test" ./cmd/gam
docker run --rm --network none --read-only --mount "type=bind,source=$tmp,target=/test,readonly" --tmpfs /tmp:rw,exec,size=128m "$base" /bin/sh -c '/test/machine.test -test.v -test.timeout=45s && /test/cli.test -test.v -test.timeout=45s'
# CLI path: actual separate invocations, no in-memory operation registry.
mkdir "$tmp/workspace"
local_op() {
  action=$1
  shift
  "$tmp/gam" operation "$action" --state-dir "$tmp/state" --workspace "$tmp/workspace" --id cli "$@"
}
local_op submit -- /bin/sh -c 'printf local-cli'
wait_for_success() {
  i=0
  while test "$i" -lt 100; do
    result=$("$@")
    state=$(printf '%s' "$result" | python3 -c 'import json,sys; print(json.load(sys.stdin)["state"])')
    case "$state" in
      succeeded) return 0 ;;
      failed | cancelled | unknown)
        printf '%s\n' "$result" >&2
        return 1
        ;;
    esac
    i=$((i + 1))
    sleep 0.05
  done
  echo "operation did not finish" >&2
  return 1
}
wait_for_success local_op query
test "$(local_op output | python3 -c 'import base64,json,sys; print(base64.b64decode(json.load(sys.stdin)["data"]).decode())')" = local-cli
ws=$("$tmp/gam" container workspace-create)
info=$("$tmp/gam" container create --image "$tag" --workspace "$ws")
mid=$(printf '%s' "$info" | python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])')
"$tmp/gam" container start --id "$mid"
printf persistent | "$tmp/gam" container write --id "$mid" result
container_op() {
  action=$1
  shift
  "$tmp/gam" container "op-$action" --id "$mid" --operation-id cli "$@"
}
container_op submit -- /bin/sh -c 'cat result; printf guest'
wait_for_success container_op query
test "$(container_op output | python3 -c 'import base64,json,sys; print(base64.b64decode(json.load(sys.stdin)["data"]).decode())')" = persistentguest
"$tmp/gam" container stop --id "$mid"
"$tmp/gam" container start --id "$mid"
wait_for_success container_op query
test "$("$tmp/gam" container read --id "$mid" result)" = persistent
"$tmp/gam" container stop --id "$mid"
"$tmp/gam" container rm --id "$mid"
mid=
"$tmp/gam" container workspace-rm --workspace "$ws"
ws=
printf '\nv0.1 local acceptance PASS\n'
