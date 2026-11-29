# Gaoge Agent Machine (GAM)

Independent, programmable compute environments for agents and automation.
GAM owns physical resources and operation facts; it does not depend on GAR,
GAS, Gaoge, or any model provider.

See [the implementation plan](docs/PLAN.md).

## Development

Go 1.25 or newer.

```sh
go test ./...
go build ./cmd/gam
go run ./cmd/gam version
```

## Local Machine

Local execution has the privileges of the calling OS user. Its workspace
bounds file APIs, not arbitrary processes.

```sh
mkdir -p /tmp/gam-demo
go run ./cmd/gam run --workspace /tmp/gam-demo -- /bin/sh -c 'printf hello > result'
go run ./cmd/gam read --workspace /tmp/gam-demo result
go run ./cmd/gam tty --workspace /tmp/gam-demo -- /bin/sh
```

## Container Machine

Docker 29 was verified locally. The Engine SDK reads the Docker environment;
on Docker Desktop, select the current context's daemon explicitly:

```sh
export DOCKER_HOST="$(docker context inspect --format '{{.Endpoints.docker.Host}}')"
go build -o /tmp/gam ./cmd/gam
# The base image must be trusted and available locally; it provides sh/sleep.
GAM_GUEST_BASE=node:24-bookworm-slim ./scripts/build-guest.sh gaoge-agent-machine:dev
ws=$(/tmp/gam container workspace-create)
info=$(/tmp/gam container create --image gaoge-agent-machine:dev --workspace "$ws")
id=$(printf '%s' "$info" | python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])')
/tmp/gam container start --id "$id"
printf hello | /tmp/gam container write --id "$id" result
/tmp/gam container run --id "$id" -- cat result
/tmp/gam container stop --id "$id"
/tmp/gam container rm --id "$id"
# The named workspace survives removal; delete it explicitly when finished.
/tmp/gam container workspace-rm --workspace "$ws"
```

The guest image reuses the local file CLI for workspace-relative file
operations. Generic Linux images supporting sh/sleep can run commands without
the guest file API. Container networking is disabled by default; the Engine
remains a trusted control plane. Full resource policies are GAM-06.
Command output is streamed; optional input is bounded before dispatch.
A disconnected or timed-out exec returns its identity and an unknown outcome,
not a cancellation receipt. Per-process cancellation and durable reconciliation
are GAM-07.

Run real Docker integration tests with `GAM_DOCKER_IMAGE` and optionally
`GAM_DOCKER_GUEST_IMAGE` set to preloaded images:

```sh
GAM_DOCKER_IMAGE=node:24-bookworm-slim \
GAM_DOCKER_GUEST_IMAGE=gaoge-agent-machine:dev go test -race -v ./machine
```
