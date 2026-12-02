# Gaoge Agent Machine (GAM)

Independent, programmable compute environments for agents and automation.
GAM owns physical resources and operation facts; it does not depend on GAR,
GAS, Gaoge, or any model provider.

See [the implementation plan](docs/PLAN.md).

## Platforms

macOS and Linux hosts are supported. Native Windows 10/11 hosts (amd64; Windows
11 amd64 is the native-verified environment, while Windows 10 and arm64 remain
follow-up validation) are supported in M6: local processes run in Job
Objects, local terminals use ConPTY, private state directories and token files
are checked with ACLs, and durable Operations run in a detached worker.
`gam serve`, Docker Desktop (Linux engine) Machines, the desktop guest and
Chrome/Edge browsers run natively; see the Windows quick start below and
[the plan](docs/PLAN.md#9-m6-windows-原生支持v04-已收口范围). The v0.4.0 release
notes and local artifact checklist are in [docs/releases/v0.4.0.md](docs/releases/v0.4.0.md).
The full v0.1–v0.3
acceptance with Windows as the Server is GAM-20; see the
[Windows acceptance record](docs/WINDOWS_ACCEPTANCE_RECORD.md) for verified
coverage and follow-up checks.

## Development

Go 1.26 or newer; release builds and quality checks use Go 1.27.4. Keep local credentials, token files, TLS private keys,
workspace data, and operation state outside the repository. The examples use
operator-selected paths and generate test credentials at runtime.

```sh
go test ./...
go build ./cmd/gam
go run ./cmd/gam version
```

Install the pinned quality tools with PowerShell 7.4 or newer on Windows,
Linux or macOS, then use the same entrypoint as CI:

```sh
pwsh -NoProfile -File scripts/install-quality-tools.ps1
go run ./tools/quality check
go run ./tools/quality fmt
```

Individual checks are `lint`, `scripts`, `test`, `build`, `dup`, and `security`.
`test` requires a working race detector and writes a skip list and product
coverage; `build` verifies all six OS/architecture targets. Reports and local
tools live in `.cache/quality/`. See [the quality guide](docs/QUALITY.md) for
coverage comparisons, CI requirements, and capability acceptance.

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

GAM v0.4.0 closes M6 Windows host support. The Windows desktop isolation
evaluation (Sandbox / Hyper-V / UIA) is documented separately; this release
does not add Windows application automation.

## Windows quick start (PowerShell)

Run from the repository in Windows PowerShell 5.1 or PowerShell 7. The token
directory gets a protected ACL (you, SYSTEM and Administrators), which the
token file inherits; `gam serve` rejects a token file that grants anyone else
access. `gam` creates the state directory with the same ACL. Keep binaries,
tokens and state outside the repository.

```powershell
$bin = Join-Path $env:LOCALAPPDATA 'Programs\gam'
New-Item -ItemType Directory -Force $bin | Out-Null
go build -o "$bin\gam.exe" ./cmd/gam
$cfg = Join-Path $env:APPDATA 'gam'
New-Item -ItemType Directory -Force $cfg | Out-Null
$me = [Security.Principal.WindowsIdentity]::GetCurrent().User.Value
icacls $cfg /inheritance:r /grant:r "*${me}:(OI)(CI)F" '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' | Out-Null
if (-not (Test-Path "$cfg\token")) {
    $bytes = New-Object byte[] 32
    [Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($bytes)
    [IO.File]::WriteAllText("$cfg\token", -join ($bytes | ForEach-Object { $_.ToString('x2') }))
}
$ws = Join-Path $env:USERPROFILE 'gam-workspace'
New-Item -ItemType Directory -Force $ws | Out-Null
& "$bin\gam.exe" serve --listen 127.0.0.1:8787 --token-file "$cfg\token" `
    --workspace $ws --state-dir (Join-Path $env:LOCALAPPDATA 'gam\operations')
```

Ctrl+C or closing the console window shuts the service down gracefully.
Local commands run natively, so use Windows programs (for example
`cmd /d /c ...`) rather than `/bin/sh`.

Docker uses Docker Desktop with the Linux engine. The Engine SDK defaults to
`npipe:////./pipe/docker_engine`; select another endpoint with `DOCKER_HOST`
or `--docker-host` (for example the `desktop-linux` context,
`npipe:////./pipe/dockerDesktopLinuxEngine`). The build scripts compile a
Linux `gam` for the Docker server architecture and build the image:

```powershell
$env:GAM_GUEST_BASE = 'node:24-bookworm-slim'   # trusted, preloaded base
.\scripts\build-guest.ps1 -Tag gaoge-agent-machine:dev
.\scripts\build-desktop.ps1 -Tag gaoge-agent-machine:desktop-dev
# Add to the serve command, for example:
#   --docker-scope personal --image gaoge-agent-machine:dev --image gaoge-agent-machine:desktop-dev
#   --browser-executable "${env:ProgramFiles(x86)}\Microsoft\Edge\Application\msedge.exe"
```

`deploy/install-gam-task.ps1` registers the serve command as a Scheduled Task
of the current user that starts at logon (no administrator rights, no Windows
service); run it with `-WhatIf` first to see the command. The task runs only
while you are logged on, in its own console window.

Integration tests read the same environment variables as on Unix:

```powershell
$env:GAM_SERVER_BINARY = "$bin\gam.exe"
$env:GAM_DOCKER_IMAGE = 'node:24-bookworm-slim'
$env:GAM_DOCKER_GUEST_IMAGE = 'gaoge-agent-machine:dev'
$env:GAM_DOCKER_DESKTOP_IMAGE = 'gaoge-agent-machine:desktop-dev'
$env:GAM_BROWSER_EXECUTABLE = "${env:ProgramFiles(x86)}\Microsoft\Edge\Application\msedge.exe"
go test -count=1 ./machine ./integration
```

The native Windows acceptance scripts require PowerShell 7.4 or newer (the
quick start and image-build scripts above also support Windows PowerShell 5.1):

```powershell
pwsh -NoProfile -File .\scripts\verify-v01.ps1
$env:GAM_BROWSER_EXECUTABLE = "${env:ProgramFiles(x86)}\Microsoft\Edge\Application\msedge.exe"
pwsh -NoProfile -File .\scripts\verify-v03.ps1
```

These use trusted preloaded `node:24-bookworm-slim` and `postgres:16-alpine`
images by default and build disposable guests from the current source.
`verify-v03.ps1` includes `verify-v02.ps1` and the Docker remote-node fixture;
it requires a real browser and desktop guest. Optional follow-up
[physical two-device acceptance](docs/REMOTE_ACCEPTANCE.md) with Windows as
the Server is recorded separately from these local checks.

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
