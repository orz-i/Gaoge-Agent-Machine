# Gaoge Agent Machine (GAM)

Independent, programmable compute environments for agents and automation.
GAM owns physical resources and operation facts; it does not depend on GAR,
GAS, Gaoge, or any model provider.

See [the implementation plan](docs/PLAN.md).

## Platforms

macOS and Linux hosts are supported. Native Windows hosts are partially
supported (M6, in progress): local processes run in Job Objects, local
terminals use ConPTY, and private state directories and `gam serve` token
files are checked with ACLs. Durable Operations run in a detached worker
that survives the submitting CLI or service exiting (GAM-17). Docker Desktop,
Chrome/Edge and `gam serve` deployment on Windows are not yet verified
(GAM-19); see [the plan](docs/PLAN.md#9-m6-windows-原生支持v04-规划).

## Development

Go 1.25 or newer. Keep local credentials, token files, TLS private keys,
workspace data, and operation state outside the repository. The examples use
operator-selected paths and generate test credentials at runtime.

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

The guest image reuses the local file and operation CLI. Generic Linux images
supporting sh/sleep can run direct commands; guest file and durable operation
APIs require GAM in the image. Images declaring Docker volumes are rejected.
Machines default to 1 CPU, 512 MiB RAM (no swap), 128 PIDs, network `none`,
and 64 MiB each for `/tmp` and `/dev/shm`. Override on `container create` with
`--nano-cpus`, `--memory`, `--pids`, `--network`, `--tmpfs`, and `--shm`
(byte-based size flags). Explicit `bridge` enables ordinary Docker networking,
not an egress allowlist. Containers run as UID 0 with capabilities dropped,
no-new-privileges, and no privileged mode or host bind mounts. This is a
trusted single-operator boundary; the rootfs and workspace have no enforced
disk quota. The Engine is a trusted control plane.

## Durable operations

For long-running work use `operation` on a trusted local machine or
`container op-*` on a GAM guest. These use the same detached worker and
persisted operation records. A stable operation ID deduplicates an identical
request within its machine generation; a conflicting request or generation
is rejected. Query and output can be called from a new SDK/CLI process.
`cancel` requests termination of the active process group and records the
observed result. An interrupted worker without a terminal receipt is `unknown`
and is never automatically replayed. A terminal receipt survives a container
stop/start; restart of an interrupted execution does not restart the command.
Guest state resides in the machine's private writable rootfs and is removed
with the machine. Keep the machine running to access its operation API.
Local state must be a private directory outside the workspace. Workloads and
their state directories share the executor identity; receipts are not an
adversarial tamper-proof audit log. Each output stream retains at most 8 MiB;
operation input is bounded at 8 MiB. Output returns base64 data, next byte
offset, and a completeness flag. State retention is managed by the operator.

```sh
# Local: use a stable binary and a private state directory.
gam operation submit --state-dir /tmp/gam-state --workspace /tmp/gam-demo --id job1 -- /bin/sh -c 'printf hello'
gam operation query --state-dir /tmp/gam-state --workspace /tmp/gam-demo --id job1
gam operation output --state-dir /tmp/gam-state --workspace /tmp/gam-demo --id job1
# Container: use an existing running GAM guest.
gam container op-submit --id "$id" --operation-id job1 -- /bin/sh -c 'printf hello'
gam container op-query --id "$id" --operation-id job1
gam container op-output --id "$id" --operation-id job1 --offset 0
gam container op-cancel --id "$id" --operation-id job1
```

Direct `run` is a separate synchronous transport API. A timed-out or disconnected
Docker exec yields its identity and an unknown outcome, not a cancellation
receipt; use a durable operation where query/cancel/reconnect is required.

## Machine Server (v0.2)

The same Core is available through an authenticated loopback-only HTTP service.
Create a private operator token and explicitly bind a trusted local workspace:

```sh
go build -o /tmp/gam ./cmd/gam
mkdir -p "$HOME/.config/gam" "$HOME/gam-workspace"
(umask 077; test -e "$HOME/.config/gam/token" || openssl rand -hex 32 > "$HOME/.config/gam/token")
/tmp/gam serve --listen 127.0.0.1:8787 \
  --token-file "$HOME/.config/gam/token" \
  --workspace "$HOME/gam-workspace" \
  --state-dir "$HOME/.local/state/gam/operations"
```

To enable Docker, rebuild the GAM guest and add `--docker-scope personal --image
gaoge-agent-machine:dev` to the service command (with the desired Docker context
endpoint in DOCKER_HOST). Use a stable scope when restarting the service.
Only allowlisted images and resources belonging to that scope are exposed.
The Go Client is in `client/`; the protocol is described in
[docs/API.md](docs/API.md). Durable operations survive a service restart;
interactive PTY connections close on disconnect. Use the current guest image for
container PTY. A systemd user-unit example is in `deploy/gam.service`.

```sh
./scripts/verify-v02.sh       # real service and Docker integration
./scripts/build-release.sh    # native binary artifacts and SHA256SUMS
```

The service is single-operator and defaults to loopback-only HTTP. Explicit
private-node access can use mutual TLS with the existing bearer token.

## Computer capabilities (v0.3)

The initial Browser API supports a fresh local Chromium profile, navigation,
page text, form actions and screenshots. The dedicated Linux desktop guest
provides a private X display, initial graphical editor, PNG screenshots,
input and explicit control transfer. See [docs/COMPUTER.md](docs/COMPUTER.md)
for the resource session API, capability limits and trusted-node TLS setup.

```sh
./scripts/build-desktop.sh gaoge-agent-machine:desktop-dev
# Select an installed Chromium executable and the built desktop image.
GAM_BROWSER_EXECUTABLE=/absolute/path/to/chromium \
GAM_DOCKER_DESKTOP_IMAGE=gaoge-agent-machine:desktop-dev ./scripts/verify-v03.sh
```

The v0.3 acceptance script requires both real capabilities and includes a
cross-network mTLS node test (`./scripts/verify-remote-node.sh`). Physical
two-device acceptance has also passed from a Windows/WSL2 client to a native
macOS server, including operation recovery after a dedicated service restart;
see the [acceptance record](docs/REMOTE_ACCEPTANCE_RECORD.md).
The initial desktop capability does not include a full desktop viewer.
The opt-in [physical two-device procedure](docs/REMOTE_ACCEPTANCE.md) uses
`scripts/verify-remote-acceptance.sh` with private runtime configuration and
an operator-controlled restart of the dedicated remote service.

## v0.1 acceptance

Run `./scripts/verify-v01.sh` with a reachable Linux Docker Engine and preloaded
`node:24-bookworm-slim` and `postgres:16-alpine` images (override with
`GAM_DOCKER_IMAGE` and `GAM_DOCKER_VOLUME_IMAGE`). It exercises real local and
Docker workloads, the race detector, vet, Linux test binaries, and CLI
reconnect, using and cleaning up dedicated resources.

Run real Docker integration tests with `GAM_DOCKER_IMAGE` and optionally
`GAM_DOCKER_GUEST_IMAGE` set to preloaded images:

```sh
GAM_DOCKER_IMAGE=node:24-bookworm-slim \
GAM_DOCKER_GUEST_IMAGE=gaoge-agent-machine:dev go test -race -v ./machine
```
