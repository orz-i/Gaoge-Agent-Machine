# Gaoge Agent Machine (GAM)

Independent, programmable compute environments for agents and automation.
GAM owns physical resources and operation facts; it does not depend on GAR,
GAS, Gaoge, or any model provider.

See [the implementation plan](docs/PLAN.md) and [the v1 API specification](docs/API.md).

## Version and components

| Component | Path / Artifact | Current version / status |
|---|---|---|
| Go CLI & Machine Server | `cmd/gam/`, `internal/server/`, `machine/` | `gam version` reports `0.4.0`. The [M6 release notes](docs/releases/v0.4.0.md) cover the native Windows preparation baseline. The latest pre-release tag is `v0.3.0-rc.3`. |
| Protocol & Go client | `api/v1/`, `client/` | The standalone `api/` module defines the v1 wire types and embeds the [JSON Schema](api/v1/schema.json). The client provides HTTP, SSE and terminal WebSocket access. |
| Windows Workbench | [workbench/README.md](workbench/README.md) | Native MyGo GUI with local service discovery, [monitoring](workbench/README.md#监控与刷新) and configurable refresh. Manage machines, workspaces, files, tasks, terminals and negotiated desktop sessions on a running GAM service. |
| Container backends | `machine/` (`docker`, `wslc`) | Linux OCI containers via Docker Engine or Windows 11 WSL Containers. WSLC runs without Docker Desktop. |
| Computer sessions | [docs/COMPUTER.md](docs/COMPUTER.md) | Local Chromium, opt-in Windows (UIA) and macOS 14+ (AX) host desktops, and private Xvfb sessions with Tk or restricted IDLE on Docker Linux. See the [M7 plan](docs/PLAN.md#10-m7-语义计算能力v05-规划) for remaining v0.5 work. |
| Android mobile (Phase 1) | [docs/MOBILE.md](docs/MOBILE.md) | Opt-in, strict-only HTTP sessions over host ADB (`adb_shell`, `UID 2000`) with fail-closed `mobile-policy.json` and minimal `app_process` DEX worker. |

## Platforms

- **macOS and Linux hosts** are supported natively (Local Machine, Docker Engine containers, Machine Server, Browser, Linux Desktop Guest, and mTLS remote nodes). macOS also supports [opt-in host desktop control](docs/COMPUTER.md#windows-and-macos-host-desktop).
- **Windows 10/11 hosts** (`amd64` verified natively on Windows 11; Windows 10 and `arm64` remain follow-up validation) are supported in M6:
  - Local processes run in Job Objects, local terminals use ConPTY, private state/token/TLS key files are enforced with Windows ACLs, and durable Operations run in detached workers.
  - Linux OCI containers run natively through either **Docker Desktop (Linux engine)** or **Windows WSL Containers (`wslc >= 2.9.3`, zero Docker Desktop)**; see [Container Machine](#container-machine) and [Windows quick start](#windows-quick-start-powershell).
  - **WSL2 distributions** run the Linux GAM binary directly. Windows clients can connect over the Remote Machine mTLS protocol. See the archived [WSL and WSLC evaluation](docs/archive/WSL_WSLC_EVALUATION.md).
  - See the [M6 plan](docs/PLAN.md#9-m6-windows-原生支持v04-已收口范围), [release notes](docs/releases/v0.4.0.md), and [Windows acceptance record](docs/archive/WINDOWS_ACCEPTANCE_RECORD.md).

## Development

The root and API modules require Go 1.26 or newer. Workbench requires Go 1.27.3
or newer. All three specify toolchain Go 1.27.4. Keep local credentials, token files, TLS private keys,
workspace data, and operation state outside the repository. The examples use
operator-selected paths and generate test credentials at runtime.

```sh
go test ./...
go -C api test ./...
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

Individual checks include `lint`, `scripts`, `test`, `api`, `build`, `dup`, `security`,
`acceptance`, `capabilities` and `desktop`.
`test` requires a working race detector and writes a skip list and product
coverage; `build` verifies all six OS/architecture targets. Reports and local
tools live in `.cache/quality/`. See [the quality guide](docs/QUALITY.md) for
coverage comparisons, CI requirements, and capability acceptance.

## Go modules and dependencies

- The [protocol module](api/go.mod) is `github.com/orz-i/Gaoge-Agent-Machine/api`
  with zero external dependencies. Import `github.com/orz-i/Gaoge-Agent-Machine/api/v1`
  for wire types, shared validation and `v1.SchemaJSON()`. The package also targets
  `wasip1/wasm` and `js/wasm`. The standalone TypeScript `web/` runtime is retired.
- The [root module](go.mod) contains both `client/` and `machine/`. The client
  imports `api/v1` directly. Both the client and Workbench build without
  `machine/`, the Docker Engine SDK or chromedp.
  `machine/` keeps compatibility aliases and delegates to `machine/browser`
  and `machine/hostdesktop`. Shared errors and Windows Job Object setup live
  under `machine/internal/`. The WSLC backend spans `machine/wslc*.go`.
- The former top-level `desktop/` GUI module is now
  [`github.com/orz-i/Gaoge-Agent-Machine/workbench`](workbench/go.mod).
  See the [Workbench guide](workbench/README.md) for its separate tests and
  portable build. [Dockerfile.desktop](Dockerfile.desktop) builds the Linux
  container desktop guest.

## Local Machine

Local execution has the privileges of the calling OS user. Its workspace
bounds file APIs, not arbitrary processes.

```sh
mkdir -p /tmp/gam-demo
go run ./cmd/gam run --workspace /tmp/gam-demo -- /bin/sh -c 'printf hello > result'
go run ./cmd/gam read --workspace /tmp/gam-demo result
go run ./cmd/gam tty --workspace /tmp/gam-demo -- /bin/sh
```

For a home PC or NAS behind NAT, pair with Gaoge over one outbound encrypted
WebSocket, then restart with the saved private credentials:

```sh
gam connect --server https://gaoge.example --pair ONE_TIME_TOKEN --workspace /trusted/workspace --state-dir /private/gam-state
gam connect --workspace /trusted/workspace --state-dir /private/gam-state
```

See [the tunnel and file coding API contracts](docs/API.md) for credentials,
streaming, search/patch limits, and guest image compatibility.

## Container Machine

GAM supports two Linux OCI container backends behind the shared `machine.ContainerBackend` contract:

- **Docker Engine** (`--runtime docker`, default) runs on macOS, Linux, and Windows Docker Desktop (Linux engine). Docker Machine records report `backend: "container"`.
- **Windows WSL Containers** (`--runtime wslc`, `backend: "wslc"`) use `wslc.exe` on Windows 11 with WSL `2.9.3+` (verified on `3.0.5.0`). The backend runs in per-user Hyper-V session VMs and requires no Docker Desktop, CGO or third-party container SDK.

### Docker Engine (`--runtime docker`)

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

### Windows WSL Containers (`--runtime wslc`)

**PID isolation warning:** WSLC cannot enforce a process/thread limit for GAM's
root workloads (`RLIMIT_NPROC` exempts UID 0). Creation, start, and guest execution
are denied by default. Only trusted workloads may opt into unbounded processes
with `--wslc-allow-unbounded-pids` (`WSLCOptions.AllowUnboundedPids` in Go).
An explicit `--pids` / `PidsLimit` is rejected even with this opt-in; use Docker
when an enforced PID limit is required. Inspection and cleanup do not need opt-in.

On Windows 11 with `wslc.exe` (`>= 2.9.3`), build a Linux `gam` binary into a
GAM guest image via `wslc build`, then pass `--runtime wslc` to `gam container`
(and optionally `--wslc-session <name>` and `--wslc-workspace-vhd-bytes <bytes>`
to allocate OS-enforced `.vhdx` hard disk-quota workspaces via WSLC's `vhd`
volume driver instead of the default `guest` driver):

```powershell
# Build a GAM guest image directly in WSLC (no Docker Desktop required):
$ctx = Join-Path $env:TEMP 'gam-wslc-guest-ctx'
New-Item -ItemType Directory -Force $ctx | Out-Null
$env:CGO_ENABLED = '0'; $env:GOOS = 'linux'; $env:GOARCH = 'amd64'
go build -trimpath -o (Join-Path $ctx 'gam') ./cmd/gam
Remove-Item Env:CGO_ENABLED, Env:GOOS, Env:GOARCH
wslc build -f Dockerfile.guest --build-arg BASE=alpine:3.20 -t gaoge-agent-machine:wslc-dev $ctx
Remove-Item -Recurse -Force $ctx

# Create a 64 MiB VHD hard-quota workspace and run a WSLC Machine:
$ws = (& "$bin\gam.exe" container workspace-create --runtime wslc --wslc-workspace-vhd-bytes 67108864).Trim()
$info = & "$bin\gam.exe" container create --runtime wslc --wslc-allow-unbounded-pids --image gaoge-agent-machine:wslc-dev --workspace $ws | ConvertFrom-Json
& "$bin\gam.exe" container start --runtime wslc --wslc-allow-unbounded-pids --id $info.id
'hello' | & "$bin\gam.exe" container write --runtime wslc --wslc-allow-unbounded-pids --id $info.id result
& "$bin\gam.exe" container op-submit --runtime wslc --wslc-allow-unbounded-pids --id $info.id --operation-id job1 -- /bin/sh -c 'cat result'
& "$bin\gam.exe" container op-query --runtime wslc --wslc-allow-unbounded-pids --id $info.id --operation-id job1
& "$bin\gam.exe" container stop --runtime wslc --id $info.id
& "$bin\gam.exe" container rm --runtime wslc --id $info.id
& "$bin\gam.exe" container workspace-rm --runtime wslc --workspace $ws
```

### Container policy and backend boundaries

The guest image reuses the local file and operation CLI. Generic Linux images
supporting `sh`/`sleep` can run direct commands; guest file, durable operation,
and interactive PTY APIs require GAM in the image. Images declaring Docker
`VOLUME`s are rejected on both backends. Machines default to 1 CPU, 512 MiB RAM,
network `none`, and 64 MiB each for `/tmp` and `/dev/shm`. Docker also defaults
to 128 PIDs. Override on
`container create` with `--nano-cpus`, `--memory`, `--pids`, `--network`,
`--tmpfs`, and `--shm` (byte-based size flags). Explicit `bridge` enables
ordinary container networking, not an egress allowlist. Containers run as UID 0
with capabilities dropped (`ALL`) and no privileged mode or host bind mounts.
This is a trusted single-operator boundary; the container engine is a trusted
control plane.

Backend-specific resource and kernel differences:

- **Docker Engine:** enforces `no-new-privileges`, cgroup `pids.max`, and no swap (`MemorySwap = Memory`); rootfs and named workspaces have no enforced disk quota.
- **Windows WSLC (`wslc 3.0.5.0` / WSL2 kernel `6.18.58.1-1`):**
  - Supports OS-enforced workspace hard disk quotas via `--wslc-workspace-vhd-bytes` (`vhd` volume driver).
  - WSL2 kernel leaves `memory.swap.max=max` (swap is not capped by cgroup).
  - WSLC CLI has no `--pids-limit`, and root bypasses `RLIMIT_NPROC`. Execution is denied unless `--wslc-allow-unbounded-pids` explicitly accepts **no PID limit**. Explicit `PidsLimit` requests are always rejected, not silently ignored.
  - WSLC CLI has no `--security-opt no-new-privileges` or `--init`. GAM sets `GAM_GUEST_NO_NEW_PRIVS=1` so guest workers apply Linux `PR_SET_NO_NEW_PRIVS` across all OS threads before spawning workloads. Direct `WSLC.Run` (`gam container run --runtime wslc`) bypasses `gam-guest` and therefore runs with `NoNewPrivs=0`. See the [archived WSLC evaluation](docs/archive/WSL_WSLC_EVALUATION.md).

## Durable operations

For long-running work use `operation` on a trusted local machine or
`container op-*` on a GAM guest (Docker or WSLC). These use the same detached
worker and persisted operation records. A stable operation ID deduplicates an
identical request within its machine generation; a conflicting request or
generation is rejected. Query and output can be called from a new SDK/CLI
process. `cancel` requests termination of the active process group and records
the observed result. An interrupted worker without a terminal receipt is
`unknown` and is never automatically replayed. A terminal receipt survives a
container stop/start; restart of an interrupted execution does not restart the
command. Guest state resides in the machine's private writable rootfs and is
removed with the machine. Keep the machine running to access its operation API.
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
# Container (Windows WSLC requires --runtime wslc --wslc-allow-unbounded-pids): use an existing running GAM guest.
gam container op-submit --id "$id" --operation-id job1 -- /bin/sh -c 'printf hello'
gam container op-query --id "$id" --operation-id job1
gam container op-output --id "$id" --operation-id job1 --offset 0
gam container op-cancel --id "$id" --operation-id job1
```

Direct `run` is a separate synchronous transport API. A timed-out or disconnected
container exec yields its identity and an unknown outcome, not a cancellation
receipt; use a durable operation where query/cancel/reconnect is required.

## Machine Server (v1 API)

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

To enable container Machines, rebuild the GAM guest and add `--docker-scope personal --image gaoge-agent-machine:dev` to the service command:

- **Docker Engine (default):** `--container-runtime docker` (optional) with the desired Docker endpoint in `DOCKER_HOST` or `--docker-host`.
- **Windows WSLC, trusted workloads without PID isolation only:** `--container-runtime wslc --wslc-allow-unbounded-pids --docker-scope personal --image gaoge-agent-machine:wslc-dev` (optionally `--wslc-session <name>` and `--wslc-workspace-vhd-bytes 67108864`). Without explicit acceptance of unbounded processes, server startup fails.

Use a stable scope when restarting the service. Only allowlisted images and
resources belonging to that scope are exposed. For conditional file writes,
send `If-Match-SHA256` on uploads or `if_match_sha256` in a patch body.
See [the file API](docs/API.md#json-and-file-api) for Go client support. Durable operations
survive a service restart; interactive PTY connections close on disconnect. Use
the current guest image for container PTY and WSLC `NoNewPrivs` hardening. A
systemd user-unit example is in `deploy/gam.service`.

```sh
./scripts/verify-v02.sh       # real service and Docker integration
./scripts/build-release.sh    # native binary artifacts and SHA256SUMS
```

The service is single-operator and defaults to loopback-only HTTP. Explicit
private-node access can use mutual TLS with the existing bearer token.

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

Container Machines on Windows support two runtimes:

1. **Docker Desktop (Linux engine, default):** the Engine SDK defaults to
   `npipe:////./pipe/docker_engine`; select another endpoint with `DOCKER_HOST`
   or `--docker-host` (for example `npipe:////./pipe/dockerDesktopLinuxEngine`).
   The build scripts compile a Linux `gam` for the Docker server architecture
   and build the guest/desktop images:

   ```powershell
   $env:GAM_GUEST_BASE = 'node:24-bookworm-slim'   # trusted, preloaded base
   .\scripts\build-guest.ps1 -Tag gaoge-agent-machine:dev
   .\scripts\build-desktop.ps1 -Tag gaoge-agent-machine:desktop-dev
   # Add to the serve command, for example:
   #   --docker-scope personal --image gaoge-agent-machine:dev --image gaoge-agent-machine:desktop-dev
   #   --browser-executable "${env:ProgramFiles(x86)}\Microsoft\Edge\Application\msedge.exe"
   ```

2. **Windows WSL Containers (`wslc >= 2.9.3`, no Docker Desktop required):**
   build a guest image with `wslc build` (see [Windows WSL Containers](#windows-wsl-containers---runtime-wslc))
   and add the following flags to `gam serve`:

   ```powershell
   #   --container-runtime wslc --wslc-allow-unbounded-pids --docker-scope personal --image gaoge-agent-machine:wslc-dev `
   #   --wslc-workspace-vhd-bytes 67108864
   ```

`deploy/install-gam-task.ps1` registers the serve command as a Scheduled Task
of the current user that starts at logon (no administrator rights, no Windows
service); run it with `-WhatIf` first to see the command. It passes
`--detach-console` by default so no console window lingers after startup; stop
the task with `Stop-ScheduledTask`. Pass `-ShowConsole` to keep the console
window open.

Integration tests read the same environment variables as on Unix, plus
`GAM_WSLC_GUEST_IMAGE` for real WSLC tests:

```powershell
$env:GAM_SERVER_BINARY = "$bin\gam.exe"
$env:GAM_DOCKER_IMAGE = 'node:24-bookworm-slim'
$env:GAM_DOCKER_GUEST_IMAGE = 'gaoge-agent-machine:dev'
$env:GAM_DOCKER_DESKTOP_IMAGE = 'gaoge-agent-machine:desktop-dev'
$env:GAM_WSLC_GUEST_IMAGE = 'gaoge-agent-machine:wslc-dev'
$env:GAM_BROWSER_EXECUTABLE = "${env:ProgramFiles(x86)}\Microsoft\Edge\Application\msedge.exe"
go test -race -count=1 ./machine ./machine/browser ./integration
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
[physical two-device acceptance](docs/archive/REMOTE_ACCEPTANCE.md) with Windows as
the Server is recorded separately from these local checks.

## Computer capabilities

For a task that must run alongside a user, [build a private desktop and run
the Go example](docs/COMPUTER.md#run-a-private-desktop). It starts a dedicated
Linux Docker Machine, grants one editor screenshot and text access, transfers
control with an operator signature and cleans up. The extension postdates
`a60289a`. Build from the current sources and check capabilities at runtime.
The CLI still reports `0.4.0`.

Select a running Machine and call `GET /v1/machines/{mid}/desktops?include=capabilities`.
The `desktop` flag describes legacy access and may be false on a Machine that
offers negotiated sessions. Use [`OpenStrictDesktop`](client/desktop_strict.go)
for any of the [four input policies](docs/API.md#match-one-profile). It checks
one complete offer, posts only to `/desktops/strict` and validates the returned
binding. If an offer is missing, stop. Never switch to shared input or the
legacy route to satisfy an isolation request.

- **Private Linux apps** use `managed` + `isolated` with an approved `appId`.
  Each session opens the Tk editor or a restricted Python IDLE editor on its
  own Xvfb. The target needs a matching Docker image and a [desktop policy](docs/COMPUTER.md#desktop-policy).
  The operator keeps the Ed25519 private key. WSLC and native Windows or
  macOS isolation have no current offer.
- **Existing host windows** use `interactive` with `read_only`, `targeted`
  or `shared` on opted-in Windows and macOS hosts. A targeted control can
  activate its application. Shared input uses the user's focus and devices.
  Selecting a monitor provides no independent keyboard or pointer.
- **Negotiated sessions** use HTTP, including through the reverse tunnel.
  Take a fresh full frame or eligible control snapshot before each action.
  Sign manual takeover, reclaim and handback. Never replay an action with
  an unknown outcome. [Workbench](workbench/README.md#桌面会话) supports
  preview and explicit manual input on its own signed private sessions.

See the [design and research](docs/DESKTOP_ISOLATION.md), [platform matrix](docs/COMPUTER.md#desktop-support-and-evidence),
[parallel-seat and IME tests](docs/DESKTOP_PARALLEL_ACCEPTANCE.md),
[remote procedure](docs/DESKTOP_REMOTE.md) and [acceptance results](docs/DESKTOP_ACCEPTANCE.md).
The [dedicated desktop check](docs/QUALITY.md#独立复验专用桌面) runs
`go run ./tools/quality desktop` on a configured Linux Engine.

### Browser and legacy desktop sessions

Check `browser` or the legacy `desktop` flag. The server and Go client limit
HTTP PNG screenshots to 16 MiB (`v1.MaxScreenshotBytes`). Without a desktop
policy file, legacy rules apply. With one, permit the full old protocol only
for the intended `legacyMachines`.

- **Browser** sessions use a fresh local Chromium profile and support DOM
  snapshots, element references and form actions. With `BrowserAction.Clear`
  omitted, `fill` replaces text and `type` appends it.
- **Windows and macOS host desktops** support display selection, region
  screenshots, keyboard and pointer input, and accessible element queries and
  actions. Enable `--allow-host-desktop` on `serve`, `connect` or daemon
  installation. On macOS, grant [Screen Recording, Accessibility and Input
  Monitoring permissions](docs/COMPUTER.md#windows-and-macos-host-desktop).
- **Linux desktop guests** run a private X display and a Tk editor. Transfer
  control with `mode` and use the returned token for input.

Browser and legacy host desktop sessions use `owner` for manual takeover
and share live JPEG frames across viewers. After handback, capture a fresh
observation before sending input. See [Computer capabilities](docs/COMPUTER.md)
for the session API and trusted-node TLS setup.

```sh
./scripts/build-desktop.sh gaoge-agent-machine:desktop-dev
# Select an installed Chromium executable and the built desktop image.
GAM_BROWSER_EXECUTABLE=/absolute/path/to/chromium \
GAM_DOCKER_DESKTOP_IMAGE=gaoge-agent-machine:desktop-dev ./scripts/verify-v03.sh
```

The v0.3 acceptance script exercises Browser and legacy desktop and includes a
cross-network mTLS node test (`./scripts/verify-remote-node.sh`). Physical
two-device acceptance has also passed from a Windows/WSL2 client to a native
macOS server, including operation recovery after a dedicated service restart.
See the [acceptance record](docs/archive/REMOTE_ACCEPTANCE_RECORD.md) for its original scope.
The opt-in [physical two-device procedure](docs/archive/REMOTE_ACCEPTANCE.md) uses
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
