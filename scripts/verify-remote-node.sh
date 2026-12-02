#!/bin/sh
# Opt-in cross-network fixture: local SDK -> Linux container private mTLS node.
# It requires a local Docker Engine, a preloaded image, and no other device.
# For two physical devices, use verify-remote-acceptance.sh instead.
set -eu
root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
cd "$root"
export DOCKER_HOST="${GAM_DOCKER_HOST:-${DOCKER_HOST:-$(docker context inspect --format '{{.Endpoints.docker.Host}}')}}"
export GAM_REMOTE_DOCKER_IMAGE="${GAM_REMOTE_DOCKER_IMAGE:-node:24-bookworm-slim}"
docker image inspect "$GAM_REMOTE_DOCKER_IMAGE" >/dev/null
case $(docker info --format '{{.Architecture}}') in
  aarch64 | arm64) arch=arm64 ;;
  x86_64 | amd64) arch=amd64 ;;
  *)
    echo "unsupported Docker architecture" >&2
    exit 1
    ;;
esac
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' HUP INT TERM
export GAM_REMOTE_LINUX_BINARY="$tmp/gam-linux"
CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -o "$GAM_REMOTE_LINUX_BINARY" ./cmd/gam
if [ -n "${GAM_QUALITY_REPORT_DIR:-}" ]; then
  go test -race -json -v -count=1 -timeout 120s -run '^TestRemoteDockerNode$' ./integration >"$GAM_QUALITY_REPORT_DIR/remote-node-tests.jsonl"
else
  go test -race -v -count=1 -timeout 120s -run '^TestRemoteDockerNode$' ./integration
fi
