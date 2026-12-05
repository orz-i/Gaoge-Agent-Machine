# Gaoge Agent Machine (GAM)

Independent, programmable compute environments for agents and automation.
GAM owns physical resources and operation facts; it does not depend on GAR,
GAS, Gaoge, or any model provider.

See [the implementation plan](docs/PLAN.md) and [the v1 API specification](docs/API.md).

## Version and current outlets

| Outlet | Path / Artifact | Current version / status |
|---|---|---|
| Go CLI & Machine Server | `cmd/gam`, `machine/`, `client/` | `gam version` reports `0.4.0` on untagged `main` (tagged pre-releases: `v0.1.0-rc.1`–`v0.3.0-rc.3`). M6 native Windows preparation is recorded in [docs/releases/v0.4.0.md](docs/releases/v0.4.0.md); `main` also includes the `api/v1` schema decoupling, Windows WSLC backend, and `web/` browser runtime below. |
| Protocol & JSON Schema | `api/v1/`, [api/v1/schema.json](api/v1/schema.json) | `v1` wire protocol (stdlib-only Go package; compiles for `GOOS=wasip1/wasm` and `GOOS=js/wasm`, exports `v1.SchemaJSON()`). |
| Container Backends | `machine/` (`docker`, `wslc`) | Linux OCI containers via Docker Engine (`backend: "docker"`) and Windows 11 WSL Containers (`backend: "wslc"`, zero Docker Desktop dependency; verified on `wslc 3.0.5.0`). |
| Computer Capabilities | `internal/server/computer.go`, [docs/COMPUTER.md](docs/COMPUTER.md) | Ephemeral Browser (fresh local Chromium profile) and Linux Desktop Guest (private Xvfb + Tk editor) sessions, plus private-node mTLS. |
| In-Browser Local Machine | `web/` (`@gaoge/agent-machine-browser`) | `0.1.0` (`private: true`, independently versioned TypeScript package; 3-tier `browser-wasi` / `browser-posix` / `browser-linux` runtime over OPFS + Web Locks). |
| Semantic Computer (M7 / v0.5) | Planned (`GAM-22`–`GAM-29`) | Planned in [docs/PLAN.md](docs/PLAN.md#10-m7-语义计算能力v05-规划); not yet implemented. |

## Platforms

- **macOS and Linux hosts** are supported natively (Local Machine, Docker Engine containers, Machine Server, Browser, Linux Desktop Guest, and mTLS remote nodes).
- **Windows 10/11 hosts** (`amd64` verified natively on Windows 11; Windows 10 and `arm64` remain follow-up validation) are supported in M6:
  - Local processes run in Job Objects, local terminals use ConPTY, private state/token/TLS key files are enforced with Windows ACLs, and durable Operations run in detached workers.
  - Linux OCI containers run natively through either **Docker Desktop (Linux engine)** or **Windows WSL Containers (`wslc >= 2.9.3`, zero Docker Desktop)**; see [Container Machine](#container-machine) and [Windows quick start](#windows-quick-start-powershell).
  - **WSL2 (`wsl.exe`) policy:** GAM runs natively as a Linux binary inside WSL2 distributions (verified on WSL2 Rocky Linux) and can be consumed from Windows over the existing Remote Machine mTLS protocol; GAM intentionally does not add a Windows-to-WSL-distro driver backend (see [docs/WSL_WSLC_EVALUATION.md](docs/WSL_WSLC_EVALUATION.md)).
  - See [docs/PLAN.md](docs/PLAN.md#9-m6-windows-原生支持v04-已收口范围), [docs/releases/v0.4.0.md](docs/releases/v0.4.0.md), and [docs/WINDOWS_ACCEPTANCE_RECORD.md](docs/WINDOWS_ACCEPTANCE_RECORD.md).
- **Modern browsers (In-Browser Local Machine)** are supported via the standalone TypeScript package in [`web/`](web/README.md) (verified in Microsoft Edge on Windows 11; Firefox/Safari matrix and full Linux kernel benchmarks remain follow-up).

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

For the standalone browser runtime package in `web/` (Node.js + npm):

```sh
cd web
npm ci
npm test
```

## Protocol and JSON Schema (`api/v1`)

The versioned v1 wire contracts live in [`api/v1`](api/v1/types.go) and depend
only on the Go standard library (`embed`, `time`). The package compiles cleanly
for `GOOS=wasip1 GOARCH=wasm` and `GOOS=js GOARCH=wasm`, and embeds the
canonical JSON Schema at [api/v1/schema.json](api/v1/schema.json) (returned by
`v1.SchemaJSON()`). `machine/` retains Go type aliases for compatibility while
`web/` validates its TypeScript wire contracts against the same schema. See
[docs/API.md](docs/API.md).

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

GAM supports two Linux OCI container backends behind the shared `machine.ContainerBackend` contract:

- **Docker Engine (`--runtime docker`, default; `backend: "docker"`)** on macOS, Linux, and Windows Docker Desktop (Linux engine).
- **Windows WSL Containers (`--runtime wslc`; `backend: "wslc"`)** on Windows 11 with WSL `2.9.3+` / `3.x` (`wslc.exe`, verified on `3.0.5.0`), running per-user isolated Hyper-V session VMs with **zero Docker Desktop dependency**, zero CGO, and zero third-party SDK dependencies.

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
128 PIDs, network `none`, and 64 MiB each for `/tmp` and `/dev/shm`. Override on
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
  - WSLC CLI has no `--security-opt no-new-privileges` or `--init`; GAM sets `GAM_GUEST_NO_NEW_PRIVS=1` so guest workers atomically apply Linux `PR_SET_NO_NEW_PRIVS` across all OS threads before spawning workloads (covering durable operations, PTY terminals, desktops, and all `gam serve` endpoints). Direct `WSLC.Run` (`gam container run --runtime wslc`) bypasses `gam-guest` and therefore runs with `NoNewPrivs=0`. See [docs/WSL_WSLC_EVALUATION.md](docs/WSL_WSLC_EVALUATION.md).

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
resources belonging to that scope are exposed. The Go Client is in `client/`;
the protocol is described in [docs/API.md](docs/API.md). Durable operations
survive a service restart; interactive PTY connections close on disconnect. Use
the current guest image for container PTY and WSLC `NoNewPrivs` hardening. A
systemd user-unit example is in `deploy/gam.service`.

```sh
./scripts/verify-v02.sh       # real service and Docker integration
./scripts/build-release.sh    # native binary artifacts and SHA256SUMS
```

The service is single-operator and defaults to loopback-only HTTP. Explicit
private-node access can use mutual TLS with the existing bearer token.

## In-Browser Machine (`web/`)

GAM also ships a standalone **In-Browser Local Machine** TypeScript runtime in
[`web/`](web/README.md) (`@gaoge/agent-machine-browser`, `0.1.0`, `private: true`)
for browser-hosted agent workloads. It is intentionally separate from the Go
six-target binary matrix (not Go `js/wasm`, no reverse tunnel to `gam serve`,
and no browser CORS exposure on the HTTP server).

All three browser tiers share an OPFS Workspace (path containment, 256 MiB file
limit, cross-tier `navigator.locks` exclusive write lock), an OPFS Operation
Store (`worker_token`, 8 MiB per-stream truncation, Web Locks liveness, and
strict `unknown` without auto-replay after tab reload), and a SHA-256
`BundleCache`:

| Tier | Backend ID | COI / SAB required | Execution & terminal |
|---|---|---|---|
| Tier 1 | `browser-wasi` | No | Dedicated Worker + `worker.terminate()` hard cancel; WASI Preview 1 synchronous VFS over OPFS `SyncAccessHandle`, built-in QuickJS-WASM, opt-in Pyodide |
| Tier 2 | `browser-posix` | Yes (`crossOriginIsolated`) | Pluggable `PosixRuntimeAdapter` (`BuiltInPosixAdapter` POSIX shell + WASI/QuickJS pipelines, `WasmerPosixAdapter`, zero-commercial-dependency `WebContainerPosixAdapter`) + `BrowserPosixTerminal` |
| Tier 3 | `browser-linux` | Yes (`crossOriginIsolated`) | OPFS SHA-256 `LinuxImageCache`, pluggable `LinuxVmEngine` (`V86LinuxEngine` with Virtio-9P sync, `Container2WasmEngine`) + `BrowserLinuxTerminal` (`@xterm/xterm`) |

```sh
cd web
npm ci
npm run typecheck
npm run build
npm run test:unit
npm run test:e2e
```

See [web/README.md](web/README.md), [docs/BROWSER_WASM_EVALUATION.md](docs/BROWSER_WASM_EVALUATION.md),
and [docs/PLAN.md](docs/PLAN.md#11-browser-machinein-browser-local-wasm2026-12-02-基线).
Current real-browser E2E coverage is verified on Windows 11 Microsoft Edge;
Firefox/Safari validation and real Linux `bzImage`/`initrd` benchmarks remain
follow-up work.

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
service); run it with `-WhatIf` first to see the command. The task runs only
while you are logged on, in its own console window.

Integration tests read the same environment variables as on Unix, plus
`GAM_WSLC_GUEST_IMAGE` for real WSLC tests:

```powershell
$env:GAM_SERVER_BINARY = "$bin\gam.exe"
$env:GAM_DOCKER_IMAGE = 'node:24-bookworm-slim'
$env:GAM_DOCKER_GUEST_IMAGE = 'gaoge-agent-machine:dev'
$env:GAM_DOCKER_DESKTOP_IMAGE = 'gaoge-agent-machine:desktop-dev'
$env:GAM_WSLC_GUEST_IMAGE = 'gaoge-agent-machine:wslc-dev'
$env:GAM_BROWSER_EXECUTABLE = "${env:ProgramFiles(x86)}\Microsoft\Edge\Application\msedge.exe"
go test -race -count=1 ./machine ./integration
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

## Computer capabilities (M4 / v0.3)

The initial Browser API supports a fresh local Chromium profile, navigation,
page text, form actions and screenshots. The dedicated Linux desktop guest
provides a private X display, initial graphical editor, PNG screenshots,
input and explicit control transfer. See [docs/COMPUTER.md](docs/COMPUTER.md)
for the resource session API, capability limits and trusted-node TLS setup.
Windows desktop application automation (UIA) is evaluated separately in
[docs/WINDOWS_DESKTOP_EVALUATION.md](docs/WINDOWS_DESKTOP_EVALUATION.md) and
is not implemented.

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
