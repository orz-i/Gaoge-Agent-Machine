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
# External devices require a separate operator invocation. Only verify-remote-node
# builds and selects the Linux binary for the cross-network phase.
skip_tests='^TestRemote(Acceptance|DesktopAcceptance|DockerNode)$'
if [ -n "${GAM_DOCKER_DESKTOP_IMAGE:-}" ]; then
  driver='^TestDockerDesktop(Worker.*|Strict.*)$'
  service='^TestStrictDesktop(Service|LegacyServer)$'
  remote='^TestRemoteDesktopAcceptanceFixture$'
  parallel='^TestDockerDesktopIsolationParallel$'
  skip_tests="$skip_tests|$driver|$service|$remote|$parallel"
fi
if [ -n "${GAM_QUALITY_REPORT_DIR:-}" ]; then
  go test -race -json -count=1 -timeout 150s -skip "$skip_tests" ./... >"$GAM_QUALITY_REPORT_DIR/capabilities-tests.jsonl"
  if [ -n "${GAM_DOCKER_DESKTOP_IMAGE:-}" ]; then
    go run ./tools/quality desktop-fixture
  fi
else
  go test -race -count=1 -timeout 150s -skip "$skip_tests" ./...
  if [ -n "${GAM_DOCKER_DESKTOP_IMAGE:-}" ]; then
    go test -race -count=1 -timeout 300s -run "$driver" ./machine
    go test -race -count=1 -timeout 360s -run "$service" ./integration
    go test -race -count=1 -timeout 180s -run "$remote" ./integration
    go test -race -count=1 -timeout 240s -run "$parallel" ./machine
  fi
fi
"$tmp/gam" version
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -o "$tmp/gam-linux" ./cmd/gam
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go test -c -o "$tmp/integration.test" ./integration
# Match the package working directory used by go test, so checks for private
# files outside the repository resolve a dedicated, read-only fixture root.
mkdir -p "$tmp/repo/integration"
docker run --rm --network none --read-only --mount "type=bind,source=$tmp,target=/test,readonly" --tmpfs /tmp:rw,exec,size=128m \
  --workdir /test/repo/integration \
  -e GAM_SERVER_BINARY=/test/gam-linux "$base" /test/integration.test -test.v -test.timeout=90s -test.skip="$skip_tests"
printf '\nv0.2 service acceptance PASS\n'
