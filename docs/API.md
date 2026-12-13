# Machine Service v1

GAM serves a single trusted operator. Plain HTTP accepts literal loopback addresses only. An explicitly configured private listener can use mutual TLS with operator-managed certificates; see [COMPUTER.md](COMPUTER.md). Every API request (including WebSocket upgrade) requires an `Authorization: Bearer` token from the configured private token file. `GET /healthz` only returns readiness. There is no browser-origin (CORS) support or public multi-tenant boundary.

The service binds one explicitly configured local workspace under the ID `local` (`backend: "local"`) and/or a scoped container backend (`--container-runtime docker` by default, `backend: "docker"`; or `--container-runtime wslc` on Windows 11 with WSL `>= 2.9.3`, `backend: "wslc"`). Scoped container resources persist in engine/volume labels under `--docker-scope`; the runtime, scope, optional WSLC options (`--wslc-session`, `--wslc-workspace-vhd-bytes`), and preloaded `--image` allowlist are startup configuration. Full 64-hex container IDs and scoped workspace volume names (`gam-workspace-<32-hex>`) are required; callers cannot select a daemon/session, host path, bind mount, or unrestricted image. The operator retains control of the container engine. The HTTP service adds no Agent execution state, database or scheduler.

## Protocol package and JSON Schema (`api/v1`)

The `github.com/orz-i/Gaoge-Agent-Machine/api/v1` package contains the wire types and shared validation. Its standard-library-only module starts at [`api/go.mod`](../api/go.mod) because Go reserves module path version suffixes for `/v2` and higher. Run `go -C api/v1 test ./...` to check the protocol independently. The package supports native targets, `GOOS=wasip1 GOARCH=wasm`, and `GOOS=js GOARCH=wasm`. `machine/` preserves Go type aliases for backward compatibility.

The canonical machine-readable schema is checked in at [`api/v1/schema.json`](../api/v1/schema.json) and exposed programmatically via `v1.SchemaJSON()`. Shared protocol limits (`x-gam-limits`):

- File upload limit: 256 MiB (`268435456` bytes) by default, configurable up to 512 MiB (`536870912` bytes)
- Operation stdin input limit: 8 MiB (`8388608` bytes)
- Operation retained output limit: 8 MiB per stream (`stdout` / `stderr`)
- Per-command receipt output limit: 16 KiB (`16384` bytes) per stream per command (`max_command_result_output_bytes`)
- Single output chunk limit: 1 MiB (`1048576` bytes)
- Browser and desktop HTTP screenshot limit: 16 MiB (`16777216` bytes)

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
| POST | /machines/{id}/files/search | `v1.SearchFilesRequest` / `v1.SearchFilesResponse` |
| POST | /machines/{id}/files/patch | `v1.PatchFileRequest` / `v1.PatchFileResponse` |
| GET, PUT, DELETE | /machines/{id}/file?path=relative | Download / upload / remove |
| POST | /machines/{id}/directories?path=relative | Create directories |

Uploads stream with a 256 MiB default limit. Set `gam serve --max-upload-bytes N` (or `server.Config.MaxUploadBytes`) to select a limit from 1 through 536870912 bytes (512 MiB); zero selects the default, and negative or larger values fail startup. The limit applies to local and container uploads; operation stdin remains limited to 8 MiB. Failed uploads preserve the existing file, and oversized uploads return HTTP 413 with code `too_large`. Download streams bytes; the Go Client checks the `Gam-Error` trailer for failure after the response started. Generic Linux images can run using the direct CLI (`gam container run`); service file, operation, terminal, and desktop functionality requires a compatible GAM guest image. Rebuild older guest images before using the updated upload protocol, PTY or WSLC `NoNewPrivs` hardening.

Search accepts `query` (1–256 Unicode characters), optional `ignore_case`, `glob`, workspace-relative starting directory `path`, and `max_results` (default/zero: 50; capped at 200; negative values are invalid). Globs use slash-separated Go `path.Match` syntax: a pattern without `/` matches each filename, and a pattern with `/` matches the workspace-relative path. Results are in lexical path order with 1-based line numbers. Each matching line produces one result, limited to 512 UTF-8 bytes. `matches` is always an array, including when empty; `truncated` means another matching line was found beyond the limit. Search skips `.git`, `node_modules`, symbolic links, special files, files larger than 1 MiB, and files containing NUL in the first 8 KiB.

Search defaults to literal substring matching. Set `regex: true` for Go RE2 patterns and `whole_word: true` to require ASCII word boundaries around a literal or pattern. Both support `ignore_case`; invalid patterns return 400 `invalid_request`. Optional `context_lines` (0–5) includes up to that many preceding `before` and following `after` lines, in file order, each limited to 512 valid UTF-8 bytes. Zero omits context arrays.

Patch accepts `path`, nonempty `old_text`, `new_text` (empty deletes the match), and optional `replace_all`. No match returns HTTP 409 `conflict` with `old_text not found`. Multiple matches without `replace_all` return HTTP 409 `conflict` with `old_text is ambiguous; provide more context or set replace_all`. Binary files and invalid requests return 400; missing files return 404; input or resulting files larger than 4 MiB return 413 `too_large`. Successful patches preserve file permission bits and publish a synced sibling temporary file by atomic rename; failed patches leave the original intact. Both APIs confine all file access to `os.Root`, reject symbolic path components, and support request cancellation. Docker and WSLC use the same implementation through `gam search-files` / `gam patch-file` in a rebuilt GAM guest image; these commands receive JSON on stdin and the path after `--workspace DIR -- PATH`.

Patches optionally accept `if_match_sha256`; uploads accept the `If-Match-SHA256` header or `if_match_sha256` query parameter (the header takes precedence). Empty values skip the check; other values must be exactly 64 hex characters, case insensitive, or return 400 `invalid_request`. A mismatching hash returns 409 `conflict` with `file modified since last read (sha256 mismatch)`; a checked upload to a missing file also returns 409. Successful patches and uploads return the published content's lowercase `sha256` alongside their existing fields. The Go client adds `UploadChecked(..., ifMatchSHA256)` returning bytes and digest; existing `Upload` callers retain their signature. Native backends add `UploadWithOptions` with `MaxBytes` and `IfMatchSHA256`, retaining `Upload` and `UploadWithLimit`. Container hash checks require a rebuilt GAM guest; unchecked uploads keep their existing guest protocol.

## Durable operations

| Method | Route under `/machines/{id}/operations/{op}` |
|---|---|
| PUT | Submit `v1.OperationRequest`; stable client-chosen ID |
| GET | Query actual `v1.OperationReceipt` |
| POST | `/cancel` (request physical process-group / Job Object termination) |
| GET | `/output?stream=stdout&offset=0&limit=32768` (`v1.OutputChunk`) |
| GET | `/events?stdout_offset=0&stderr_offset=0` (SSE `v1.OutputEvent`) |

The body of submission is `v1.OperationRequest` (aliased as `machine.OperationRequest`); output chunks carry base64 `data`, `next_offset` and `complete`. Nonzero command exit is an observed terminal failure, not an HTTP transport error. If transport fails after dispatch, use the same identity to query. Never invent a new ID and replay an uncertain operation. Local receipts bind to the workspace generation; the external `local` alias is stable across server restarts. Container receipts (`docker` and `wslc`) bind to the full machine ID and the actual running guest generation. Keep the guest running to access operation state.

Submit either the existing `command` or `commands` (1–16 commands with nonempty argument vectors). Supplying both populated forms is invalid. A batch runs sequentially, shares the retained output streams, and passes `input` only to its first command. By default, dispatch errors and nonzero exits stop the batch immediately; the receipt retains the first command's start time and the final executed command's exit code and signal. Set `continue_on_error: true` to execute the remaining commands after a nonzero exit or dispatch error. If any command fails, the overall receipt is `failed`, with the first failing command's nonzero exit code (or `1` when no exit code is available) and the first error message, if any. If all succeed, it is `succeeded` with exit code `0`.

Receipts include `results` for batches of more than one command, or whenever `continue_on_error` is true. Each entry records an executed command's zero-based `index`, terminal `state` (`succeeded`, `failed`, or `cancelled`), `started_at`, `finished_at`, optional `exit_code` (only if the process started), `signal`, `error`, `stdout`, `stderr`, and stream truncation flags. Dispatch errors use attempt timestamps. Unexecuted commands have no entry. Single-command requests with the default flag omit `results`. Each result captures up to 16 KiB per stream as valid UTF-8, discarding invalid byte sequences and an incomplete final character; `stdout_truncated` / `stderr_truncated` indicate output beyond that byte limit. Per-command capture does not reduce the separate retained output files or offset-based output API, which keep their existing 8 MiB per-stream limit.

Cancellation always stops the batch, including when `continue_on_error` is true. Optional `timeout_ms` is zero for no custom timeout or 100–600000 for one deadline covering the whole batch. Expiry records `failed` with `operation timed out`; explicit cancellation records `cancelled`. The interrupted command's result is `cancelled`. The complete batch, input, timeout, and `continue_on_error` flag participate in operation ID deduplication; changing any of them for the same ID returns a conflict.

SSE emits `output`, `receipt` or `error` events. Use each stream's `next_offset` after consuming its data; reconnect by specifying both offsets. Streams finish when the terminal receipt and retained output have been consumed, or an `unknown` receipt is observed with no more available output. The server does not maintain an event journal.

## Interactive terminals

`GET /machines/{id}/terminal` upgrades to an authenticated WebSocket; `Machine.terminal` advertises PTY capability. The first JSON message is `start` with positive `rows` and `cols`, and an optional `command`. An omitted command or empty argument vector selects an interactive shell in the workspace: local Windows prefers `powershell.exe` from PATH and falls back to `cmd.exe`; local Unix uses nonempty `SHELL` or `/bin/sh`; Docker and WSLC use `/bin/sh` with `Dir: "."`. Later client messages are `input` (base64 `data`), `resize` (`rows`/`cols`), or `close`. Server messages are `output` (base64 `data`), `exit` (`v1.ProcessResult`), or `error`. The Go Client owns the handshake and frame types (`v1.TerminalMessage`). Terminals are connection-scoped; unlike durable operations they are not resumed on reconnect. Disconnect closes the local PTY (Unix PTY or Windows ConPTY); a container guest (`docker` or `wslc`) receives a close request and has a 15-second control lease as a fallback for lost transport. Loss of a connection alone is not proof of physical cancellation. The guest reuses the same process supervisor and PTY as the local backend.

## Computer capabilities and remote mTLS

Ephemeral Browser (`/v1/machines/{id}/browsers...`, local backend) and Linux Desktop Guest (`/v1/machines/{id}/desktops...`, container backends with a desktop-enabled guest image) routes, control-token leasing, and private-node mTLS transport (`--tls-cert`, `--tls-key`, `--client-ca`) are specified in [COMPUTER.md](COMPUTER.md).

## Deployment and compatibility

Run a native GAM binary on macOS, Linux, or Windows 10/11 (`amd64` verified natively on Windows 11). Keep the token and TLS private keys private (Unix mode `0600` or Windows owner + protected DACL), configure a trusted workspace, and keep the state directory outside it. For container Machines, explicitly configure a persistent `--docker-scope` and a preloaded GAM guest image allowlist:

- **Docker Engine (`--container-runtime docker`, default):** enforces `no-new-privileges`, cgroup `pids.max`, and no swap; workspaces have no hard disk quota.
- **Windows WSLC (`--container-runtime wslc`, Windows 11 with `wslc >= 2.9.3`):** requires no Docker Desktop and supports OS-enforced hard disk quotas on workspaces via `--wslc-workspace-vhd-bytes` (`vhd` volume driver). Under WSL2 kernel `6.18.58.1-1`, `memory.swap.max` remains `max`. **PID limits are unsupported:** root bypasses `RLIMIT_NPROC`, so startup fails unless the operator explicitly passes `--wslc-allow-unbounded-pids` (`WSLCOptions.AllowUnboundedPids`). This compatibility mode accepts unbounded processes; an explicit `pids_limit` in a creation request is still rejected rather than ignored. Use Docker for enforced PID limits. All guest-managed service paths (`gam serve` files/operations/PTY/desktop) enforce Linux `PR_SET_NO_NEW_PRIVS` across all worker OS threads via `GAM_GUEST_NO_NEW_PRIVS=1` (direct CLI `WSLC.Run` bypasses `gam-guest` and runs with `NoNewPrivs=0`).

Plain HTTP listeners remain loopback-only. Explicit private-node mutual TLS is available with operator-managed certificates, or a trusted external access layer can forward the loopback connection. For outbound enrollment behind NAT, see `gam connect` below. Do not place an untrusted workload in the operator's native environment. Same-identity guest state is not an adversarial audit log.

The sample `deploy/gam.service` is a systemd user unit using `KillMode=process` so durable workers survive HTTP service restarts. On Windows, `deploy/install-gam-task.ps1` registers an equivalent current-user logon Scheduled Task; detached Operation workers break away from the caller Job when permitted. Use Operation cancellation for active tasks; host shutdown or loss of a worker can leave an `unknown` outcome.

## Outbound reverse tunnel (`gam connect`)

```sh
gam connect --server https://gaoge.example --pair ONE_TIME_TOKEN --name "home PC" --workspace /trusted/workspace --state-dir /private/gam-state
# Restart using saved credentials, without consuming another pairing token:
gam connect --workspace /trusted/workspace --state-dir /private/gam-state
```

Initialize a local-first workbench without a Gaoge account, pairing token, or
tunnel credentials:

```sh
# Foreground; Ctrl+C shuts down the listener and records stopped metadata.
gam connect --local-only --workspace /trusted/workspace --state-dir /private/gam-state

# Or install the same local-only listener as a user service that survives the
# invoking terminal. The service mode is saved with its private definition.
gam connect --local-only --daemon --workspace /trusted/workspace --state-dir /private/gam-state
# Equivalent explicit service installation:
gam daemon install --local-only --workspace /trusted/workspace --state-dir /private/gam-state
gam daemon status --json
gam daemon stop
gam daemon start
gam daemon restart
```

For the desktop's default automatic discovery, use the default state directory:
run `gam connect --local-only --workspace DIR` from the portable bundle, then open
`gam-workbench.exe`. Keep the terminal open for foreground operation, or explicitly
add `--daemon` to install the background service. The desktop verifies the private
state in `os.UserConfigDir()/gam` automatically; “重新发现本机 GAM” retries discovery
if the service starts later. A custom `--state-dir` requires a manually configured
desktop connection. Service installation and start/stop/restart remain CLI actions.

Local-only uses the same authenticated loopback API, trusted workspace,
operation workers, private `management.json`, and `local-management-token` as
normal connect. It never reads or creates tunnel credentials and reports
`tunnel_state: stopped`. `--local-only` cannot be combined with `--pair` or
`--server`. To opt in to Gaoge later, explicitly pair and reinstall the
background service with `gam connect --server URL --pair TOKEN --daemon` and
the same workspace/state paths; this deliberately switches the saved service
back to tunnel mode and is not automated by local-only controls.

`gam daemon status --json` keeps service-manager facts (`service.installed`,
`service.running`, and the saved definition/log/workspace paths) separate from
the authenticated runtime (`runtime.verified` and `runtime.status`). The saved
runtime is not treated as live merely because a service manager reports a
running task. The response never includes either local or tunnel bearer tokens.
The JSON fields are `mode` (`local-only` or `tunnel`), `service` with
`installed`, `running`, `path`, `logPath`, `workspace`, `stateDir`, and `runtime`
with `available`, `verified`, and optional `status` (the existing ConnectStatus
contract). With `verified: false`, `status` is historical saved metadata.
`start`, `stop`, and `restart` act only on the saved GAM user service and leave
detached durable operation workers alone. On Windows, a legacy task that still
uses the old PowerShell child wrapper is rejected by start/stop/restart and
replacement install: it can leave GAM running after the task ends, so GAM will
not claim it stopped or replace it while that process is unverified.
For a legacy wrapper task, manually stop the GAM instance and verify both its
listener and its child have exited, remove `GaogeAgentMachineConnect` in Windows
Task Scheduler, then run `gam daemon install` to create the direct task. Keep
the private state/config and credentials. This implementation does not
automatically migrate an unverified legacy child.

The local listener alone handles `POST /v1/management/shutdown`; the tunnel's
core handler returns 404 for it. The request requires the private local bearer
token, no browser Origin, and `X-GAM-Instance-ID`, `X-GAM-PID`, and
`X-GAM-Started-At` (RFC3339Nano) matching the authenticated status snapshot.
Mismatch returns 409 without stopping anything. Windows stop disables only the
saved task, sends this instance-bound shutdown request, and waits for its task
instances to exit; it returns an error if shutdown cannot be verified. It does
not terminate process names, PID trees, or detached operation workers.

`--workspace` defaults to the current directory. `--state-dir` defaults to `gam` under the OS user configuration directory and must be private and outside the workspace. `--credentials-file` defaults to `<state-dir>/tunnel-credentials.json`; its JSON keys are `serverURL`, `nodePublicID`, `tunnelToken`, and `tunnelPath`. Credentials are synced and atomically saved with Unix mode 0600 or a protected Windows owner DACL. An explicit `--server` on restart must match the saved origin; pair explicitly to change servers. `--name` is sent only during pairing.

`gam connect` also starts one authenticated local management listener using the same `server.Server` instance as the outbound tunnel (or as the entire local-only service). `--local-listen` accepts only a literal loopback IP and numeric port, including port `0`; it defaults to `127.0.0.1:0` so it does not collide with `gam serve`. The selected address is recorded in the private `<state-dir>/management.json` discovery file. That versioned file contains `version`, `instance_id`, `pid`, `process_running`, `local_api {listening,address}`, `tunnel_state`, `started_at`, and `updated_at`; it never contains the outbound tunnel token. The separate private `<state-dir>/local-management-token` file holds the persistent local bearer credential. Both files use the existing private atomic-write checks. A process crash leaves the last snapshot as historical; `gam daemon status` labels it unverified unless it can authenticate to the saved loopback address and match the instance identity.

Authenticated `GET /v1/management/status` returns the public `api/v1.ConnectStatus` contract. `process_running`, `local_api.listening`, and `tunnel_state` are independent facts. Tunnel states are `connecting`, `connected` (only after the WebSocket handshake), `disconnected` (after loss before reconnect), and `stopped` (local-only mode or cancellation/shutdown). Health remains the unauthenticated readiness-only `GET /healthz`; the management status endpoint is authenticated.

The Go client exposes `Client.ManagementStatus(ctx)` through its normal bearer request path; non-2xx responses return `*client.APIError`. The desktop workbench attempts discovery in `os.UserConfigDir()/gam` on startup, with an explicit “重新发现本机 GAM” action to retry. Discovery checks the private state directory and uses `connectstate.LoadRuntime` for `<state-dir>/management.json` and `connectstate.LoadToken` for `<state-dir>/local-management-token`. It requires version 1, a running process, a listening literal loopback IP with a nonzero port, and an authenticated live response matching `instance_id`, `pid`, `started_at`, and the saved listener address. Stopped, stale, malformed, missing or non-private state fails closed to the normal setup/empty state. The token stays in the session-only profile and never enters `ProfileInfo`, UI snapshots, logs or workbench persistence. Discovery never reads `<state-dir>/tunnel-credentials.json`; remote profiles are manually configured and HTTPS-only.

Pairing posts `pairingToken`, optional `name`, hostname, `backends: ["local"]`, and the running local machine's capabilities to `/api/v1/machines/tunnel/pair`. The Gaoge `data` envelope supplies the node identity, tunnel token, and connection path. The client then opens WSS using `Authorization: Bearer <tunnelToken>` and `X-GAM-Node-ID`. HTTP/WS requires a literal loopback address or explicit `--allow-insecure-http` for testing. Pairing never follows redirects.

The frozen v1 tunnel transports `req_start`, `req_end`, `req_cancel`, `res_start`, and `res_end` as JSON WebSocket text messages with camelCase `streamID`. Binary messages use kind 1 (request) or 2 (response), a big-endian uint16 stream-ID byte length, the UTF-8 stream ID, and at most 64 KiB of raw body payload. Up to 64 concurrent HTTP streams dispatch directly to the GAM handler with a fresh internal bearer token. Request bodies stream through independent pipes; response writes and flushes stream immediately, and `res_end` preserves declared trailers, including `Gam-Error`. Each request queue holds up to 128 chunks (at most 8 MiB); a full queue applies up to 100 ms of backpressure before cancelling that stream, allowing cancellation and other streams to continue. WebSocket writes are serialized, with Ping/Pong keepalive and capped reconnect backoff from 1 to 30 seconds. Disconnect cancels active requests; reconnect never replays them. Ctrl+C cancels the tunnel and its active handlers.

Tunnel v2 adds optional duplex streams on the same connection without changing any v1 HTTP/SSE frames. Control messages are JSON text frames:

| Direction | Type | Fields |
|---|---|---|
| Backend → GAM | `ws_open` | `streamID`, `path`, optional `headers` (HTTP header arrays) |
| GAM → Backend | `ws_ready` | `streamID`, `status: 101` |
| Either | `ws_close` | `streamID`, WebSocket close `status`, optional public `error` |

Duplex payloads use the same binary envelope: `[kind: 1 byte][streamIDLen: uint16 BE][UTF-8 streamID][payload: at most 64 KiB]`. Each chunk represents one complete WebSocket message, including empty messages; larger messages are rejected.

| Kind | Direction | WebSocket payload |
|---|---|---|
| 3 | Backend → GAM | Text |
| 4 | Backend → GAM | Binary |
| 5 | GAM → Backend | Text |
| 6 | GAM → Backend | Binary |

`/v1/machines/{routeID}/terminal` is the currently supported duplex route. GAM verifies the target and terminal capability before `ws_ready`; the backend then sends a JSON `start` message in kind 3. Terminal responses use JSON in kind 5. A normal process exit sends `exit` before `ws_close` with status 1000. Invalid or unsupported paths close only their stream with status 1008; capacity rejection uses 1013, invalid text/terminal JSON uses 1007, and unexpected handler failures use a sanitized 1011 error. Direct terminal WebSockets retain their authentication and Origin checks. The in-process tunnel route requires no HTTP hijacking or browser-origin handshake.

HTTP and duplex streams share a 64-stream limit and a stream-ID namespace. Duplex input has the same bounded 128-message queue and 100 ms backpressure timeout as HTTP input. Closing a stream, disconnecting the tunnel, cancellation, or server shutdown releases its PTY and waits for local process-tree termination. Reconnection starts with no active streams and never replays terminal input.

Embedding applications may set `tunnel.Config.WSHandler`; otherwise GAM detects `TunnelWSHandler` on `Config.Handler`. `TunnelWSConn.Ready` accepts the stream, and its message methods preserve text/binary message boundaries. A handler must honor its context; `Close` unblocks reads, and returning from the handler completes the `ws_close` exchange. The generic framing supports future browser screencast and port routes, which the current server rejects until explicitly implemented.
