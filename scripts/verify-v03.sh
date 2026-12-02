#!/bin/sh
# M4 acceptance deliberately requires actual browser and desktop capability.
set -eu
root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
cd "$root"
: "${GAM_BROWSER_EXECUTABLE:?Set GAM_BROWSER_EXECUTABLE to an explicitly installed Chromium executable}"
: "${GAM_DOCKER_DESKTOP_IMAGE:?Set GAM_DOCKER_DESKTOP_IMAGE to a prebuilt GAM desktop guest}"
test -x "$GAM_BROWSER_EXECUTABLE"
export GAM_BROWSER_EXECUTABLE GAM_DOCKER_DESKTOP_IMAGE
export DOCKER_HOST="${GAM_DOCKER_HOST:-${DOCKER_HOST:-$(docker context inspect --format '{{.Endpoints.docker.Host}}')}}"
test "$(docker image inspect "$GAM_DOCKER_DESKTOP_IMAGE" --format '{{index .Config.Labels "org.gaoge.gam.desktop"}}')" = 1
# Reuse the established full service verification. It builds the standard
# guest and runs optional real Browser/Desktop tests with these variables.
./scripts/verify-v02.sh
./scripts/verify-remote-node.sh
printf '\nv0.3 computer capability and cross-network node acceptance PASS\n'
