#!/bin/sh
# External, operator-provisioned physical node only. Never starts a local node.
set -eu
umask 077
root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd -P)
: "${GAM_REMOTE_ACCEPTANCE_CONFIG:?Set the absolute path to private acceptance JSON outside the repository}"
phase=${1:-core}
case "$phase" in
  core | prepare-restart | verify-restart) ;;
  *)
    printf 'Use core, prepare-restart or verify-restart.\n' >&2
    exit 1
    ;;
esac
case "$GAM_REMOTE_ACCEPTANCE_CONFIG" in
  /*) ;;
  *)
    printf 'Configuration requires an absolute path.\n' >&2
    exit 1
    ;;
esac
config_dir=$(CDPATH='' cd -- "$(dirname -- "$GAM_REMOTE_ACCEPTANCE_CONFIG")" && pwd -P)
case "$config_dir" in
  "$root" | "$root"/*)
    printf 'Configuration and logs must stay outside the repository.\n' >&2
    exit 1
    ;;
esac
# Even helper failures may contain an endpoint or generation with host paths.
# Keep all Go output private; only this fixed summary is safe to share.
log=$(mktemp "$config_dir/acceptance-$phase.XXXXXX")
export GAM_REMOTE_ACCEPTANCE_PHASE="$phase"
cd "$root"
if go test -v -count=1 -timeout 120s -run '^TestRemoteAcceptance$' ./integration >"$log" 2>&1; then
  if [ "$phase" = prepare-restart ]; then
    printf 'Remote acceptance PREPARED; remote operator must restart only the dedicated GAM server within 10 minutes.\n'
  else
    printf 'Remote acceptance %s PASS; details retained beside private configuration.\n' "$phase"
  fi
else
  printf 'Remote acceptance %s FAILED; inspect the protected log beside configuration.\n' "$phase" >&2
  exit 1
fi
