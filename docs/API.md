# Machine Service v1

GAM serves a single trusted operator. Plain HTTP accepts literal loopback addresses only. An explicitly configured private listener can use mutual TLS with operator-managed certificates; see [COMPUTER.md](COMPUTER.md). Every API request (including WebSocket upgrade) requires an `Authorization: Bearer` token from the configured private token file. `GET /healthz` only returns readiness. There is no browser-origin (CORS) support or public multi-tenant boundary.

The service binds one explicitly configured local workspace under the ID `local` (`backend: "local"`) and/or a scoped container backend (`--container-runtime docker` by default, `backend: "docker"`; or `--container-runtime wslc` on Windows 11 with WSL `>= 2.9.3`, `backend: "wslc"`). Scoped container resources persist in engine/volume labels under `--docker-scope`; the runtime, scope, optional WSLC options (`--wslc-session`, `--wslc-workspace-vhd-bytes`), and preloaded `--image` allowlist are startup configuration. Full 64-hex container IDs and scoped workspace volume names (`gam-workspace-<32-hex>`) are required; callers cannot select a daemon/session, host path, bind mount, or unrestricted image. The operator retains control of the container engine. The HTTP service adds no Agent execution state, database or scheduler.

## Protocol package and JSON Schema (`api/v1`)

Canonical wire types reside in the Go package `api/v1` (stdlib-only: `embed`, `time`), compiling cleanly across native targets as well as `GOOS=wasip1 GOARCH=wasm` and `GOOS=js GOARCH=wasm`. `machine/` preserves Go type aliases to `api/v1` for backward compatibility.

The canonical machine-readable schema is checked in at [`api/v1/schema.json`](../api/v1/schema.json) and exposed programmatically via `v1.SchemaJSON()`. Shared protocol limits (`x-gam-limits`):

- File upload limit: 256 MiB (`268435456` bytes) by default, configurable up to 512 MiB (`536870912` bytes)
- Operation stdin input limit: 8 MiB (`8388608` bytes)
- Operation retained output limit: 8 MiB per stream (`stdout` / `stderr`)
- Single output chunk limit: 1 MiB (`1048576` bytes)

## JSON and file API

All routes below are relative to `/v1`. Non-2xx errors contain `code`, `message` and, when available, the observed operation `receipt`. Create may return `202` with a known container identity when the final inspect failed; inspect before assuming its state. Empty success bodies use `204`.

| Method | Route | Request / response |
|---|---|---|
| GET | /machines | Machine list (`backend`: `local`, `docker`, or `wslc`) |
| POST | /machines | `v1.CreateMachine` / `v1.Machine` (container backends: `docker` or `wslc`) |
| GET | /machines/{id} | `v1.Machine` |
| POST | /machines/{id}/start or /stop | Container lifecycle (`docker` or `wslc`) |
| DELETE | /machines/{id} | Remove stopped container machine; retain workspace |
| GET, POST | /workspaces | List or allocate a scoped container workspace (`guest` or WSLC `vhd` hard-quota volume) |
| DELETE | /workspaces/{id} | Remove unused scoped container workspace |
| GET | /machines/{id}/files?path=. | Directory entries (`[]v1.Entry`) |
| GET, PUT, DELETE | /machines/{id}/file?path=relative | Download / upload / remove |
| POST | /machines/{id}/directories?path=relative | Create directories |

Uploads stream with a 256 MiB default limit. Set `gam serve --max-upload-bytes N` (or `server.Config.MaxUploadBytes`) to select a limit from 1 through 536870912 bytes (512 MiB); zero selects the default, and negative or larger values fail startup. The limit applies to local and container uploads; operation stdin remains limited to 8 MiB. Failed uploads preserve the existing file, and oversized uploads return HTTP 413 with code `too_large`. Download streams bytes; the Go Client checks the `Gam-Error` trailer for failure after the response started. Generic Linux images can run using the direct CLI (`gam container run`); service file, operation, terminal, and desktop functionality requires a compatible GAM guest image. Rebuild older guest images before using the updated upload protocol, PTY or WSLC `NoNewPrivs` hardening.

## Durable operations

| Method | Route under `/machines/{id}/operations/{op}` |
|---|---|
| PUT | Submit `v1.OperationRequest`; stable client-chosen ID |
| GET | Query actual `v1.OperationReceipt` |
| POST | `/cancel` (request physical process-group / Job Object termination) |
| GET | `/output?stream=stdout&offset=0&limit=32768` (`v1.OutputChunk`) |
| GET | `/events?stdout_offset=0&stderr_offset=0` (SSE `v1.OutputEvent`) |

The body of submission is `v1.OperationRequest` (aliased as `machine.OperationRequest`); output chunks carry base64 `data`, `next_offset` and `complete`. Nonzero command exit is an observed terminal failure, not an HTTP transport error. If transport fails after dispatch, use the same identity to query. Never invent a new ID and replay an uncertain operation. Local receipts bind to the workspace generation; the external `local` alias is stable across server restarts. Container receipts (`docker` and `wslc`) bind to the full machine ID and the actual running guest generation. Keep the guest running to access operation state.

SSE emits `output`, `receipt` or `error` events. Use each stream's `next_offset` after consuming its data; reconnect by specifying both offsets. Streams finish when the terminal receipt and retained output have been consumed, or an `unknown` receipt is observed with no more available output. The server does not maintain an event journal.

## Interactive terminals

`GET /machines/{id}/terminal` upgrades to an authenticated WebSocket; `Machine.terminal` advertises PTY capability. The first JSON message is `start` with `command`, `rows` and `cols`. Later client messages are `input` (base64 `data`), `resize` (`rows`/`cols`), or `close`. Server messages are `output` (base64 `data`), `exit` (`v1.ProcessResult`), or `error`. The Go Client owns the handshake and frame types (`v1.TerminalMessage`). Terminals are connection-scoped; unlike durable operations they are not resumed on reconnect. Disconnect closes the local PTY (Unix PTY or Windows ConPTY); a container guest (`docker` or `wslc`) receives a close request and has a 15-second control lease as a fallback for lost transport. Loss of a connection alone is not proof of physical cancellation. The guest reuses the same process supervisor and PTY as the local backend.

## Computer capabilities and remote mTLS

Ephemeral Browser (`/v1/machines/{id}/browsers...`, local backend) and Linux Desktop Guest (`/v1/machines/{id}/desktops...`, container backends with a desktop-enabled guest image) routes, control-token leasing, and private-node mTLS transport (`--tls-cert`, `--tls-key`, `--client-ca`) are specified in [COMPUTER.md](COMPUTER.md).

## In-Browser Machine (`web/`) contract alignment

The HTTP Machine Service intentionally does not expose CORS headers or browser-origin access; browsers cannot safely supply mTLS client certificates or custom WebSocket `Authorization` headers. For browser-hosted agent workloads, GAM provides a standalone **In-Browser Local Machine** TypeScript runtime in [`web/`](../web/README.md) (`@gaoge/agent-machine-browser`).

- In-browser `Machine.backend` values are `browser-wasi` (Tier 1), `browser-posix` (Tier 2), and `browser-linux` (Tier 3).
- Wire helpers (`toWireCommand`, `toWireTerminalSize`, `toWireMachine`), `OperationState`, `OperationReceipt`, `OutputChunk`, and all byte limits align with [`api/v1/schema.json`](../api/v1/schema.json) and are checked by cross-language schema drift tests.
- Operations persist in OPFS outside the workspace and use Web Locks for liveness; reloading or closing the tab terminates running workers and yields `unknown` on subsequent queries without automatic replay.

## Deployment and compatibility

Run a native GAM binary on macOS, Linux, or Windows 10/11 (`amd64` verified natively on Windows 11). Keep the token and TLS private keys private (Unix mode `0600` or Windows owner + protected DACL), configure a trusted workspace, and keep the state directory outside it. For container Machines, explicitly configure a persistent `--docker-scope` and a preloaded GAM guest image allowlist:

- **Docker Engine (`--container-runtime docker`, default):** enforces `no-new-privileges`, cgroup `pids.max`, and no swap; workspaces have no hard disk quota.
- **Windows WSLC (`--container-runtime wslc`, Windows 11 with `wslc >= 2.9.3`):** requires no Docker Desktop and supports OS-enforced hard disk quotas on workspaces via `--wslc-workspace-vhd-bytes` (`vhd` volume driver). Under WSL2 kernel `6.18.58.1-1`, `memory.swap.max` remains `max`. **PID limits are unsupported:** root bypasses `RLIMIT_NPROC`, so startup fails unless the operator explicitly passes `--wslc-allow-unbounded-pids` (`WSLCOptions.AllowUnboundedPids`). This compatibility mode accepts unbounded processes; an explicit `pids_limit` in a creation request is still rejected rather than ignored. Use Docker for enforced PID limits. All guest-managed service paths (`gam serve` files/operations/PTY/desktop) enforce Linux `PR_SET_NO_NEW_PRIVS` across all worker OS threads via `GAM_GUEST_NO_NEW_PRIVS=1` (direct CLI `WSLC.Run` bypasses `gam-guest` and runs with `NoNewPrivs=0`).

Plain HTTP remains loopback-only. Explicit private-node mutual TLS is available with operator-managed certificates, or a trusted external access layer can forward the loopback connection. Automatic remote enrollment is not provided. Do not place an untrusted workload in the operator's native environment. Same-identity guest state is not an adversarial audit log.

The sample `deploy/gam.service` is a systemd user unit using `KillMode=process` so durable workers survive HTTP service restarts. On Windows, `deploy/install-gam-task.ps1` registers an equivalent current-user logon Scheduled Task; detached Operation workers break away from the caller Job when permitted. Use Operation cancellation for active tasks; host shutdown or loss of a worker can leave an `unknown` outcome.
