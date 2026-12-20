#!/bin/sh
# M4 acceptance deliberately requires actual browser and desktop capability.
set -eu
root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
cd "$root"
: "${GAM_BROWSER_EXECUTABLE:?Set GAM_BROWSER_EXECUTABLE to an explicitly installed Chromium executable}"
: "${GAM_DOCKER_DESKTOP_IMAGE:?Set GAM_DOCKER_DESKTOP_IMAGE to a prebuilt GAM desktop guest}"
if [ ! -x "$GAM_BROWSER_EXECUTABLE" ]; then
  printf 'GAM_BROWSER_EXECUTABLE is not executable: %s\n' "$GAM_BROWSER_EXECUTABLE" >&2
  exit 1
fi
export GAM_BROWSER_EXECUTABLE GAM_DOCKER_DESKTOP_IMAGE
export DOCKER_HOST="${GAM_DOCKER_HOST:-${DOCKER_HOST:-$(docker context inspect --format '{{.Endpoints.docker.Host}}')}}"
if ! desktop_label=$(docker image inspect "$GAM_DOCKER_DESKTOP_IMAGE" --format '{{index .Config.Labels "org.gaoge.gam.desktop"}}' 2>&1); then
  printf 'could not inspect GAM desktop image %s: %s\n' "$GAM_DOCKER_DESKTOP_IMAGE" "$desktop_label" >&2
  exit 1
fi
if [ "$desktop_label" != 1 ]; then
  printf 'GAM desktop image %s has org.gaoge.gam.desktop=%s, expected 1\n' "$GAM_DOCKER_DESKTOP_IMAGE" "$desktop_label" >&2
  exit 1
fi
# Reuse the established full service verification. It builds the standard
# guest and runs optional real Browser/Desktop tests with these variables.
./scripts/verify-v02.sh
./scripts/verify-remote-node.sh
printf '\nv0.3 computer capability and cross-network node acceptance PASS\n'
