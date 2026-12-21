# Machine Service v1

GAM serves a single trusted operator. Plain HTTP accepts literal loopback addresses only. An explicitly configured private listener can use [mutual TLS](COMPUTER.md#explicit-trusted-node-transport) with operator-managed certificates. Each `/v1` request, including a direct WebSocket upgrade, requires `Authorization: Bearer <token>`. The unauthenticated `GET /healthz` returns `status`, `os`, `arch` and `defaultShell`.

The service can bind a trusted local workspace as `local`, a scoped container runtime, or both. `--container-runtime` selects `docker` (default) or `wslc`. The built-in Docker backend reports `backend: "container"` on Machine records, while WSLC reports `backend: "wslc"`. The operator sets `--docker-scope`, the preloaded `--image` allowlist and any WSLC options at startup. Container and volume labels preserve scope ownership. Requests use full 64-hex container IDs and scoped workspace names (`gam-workspace-<32-hex>`). Callers cannot select a daemon, session, host path, bind mount or unrestricted image.

## Protocol package and JSON Schema (`api/v1`)

[`api/go.mod`](../api/go.mod) declares the standalone module `github.com/orz-i/Gaoge-Agent-Machine/api` with zero external dependencies. Import `github.com/orz-i/Gaoge-Agent-Machine/api/v1` (package `v1`) for wire types, shared limits and validation. The package uses only the Go standard library and supports native, `wasip1/wasm` and `js/wasm` targets. Run `go -C api test ./...` from the repository root to test it independently.

The [root module](../go.mod) contains the Go client and the machine implementations. `client/` uses `api/v1` directly. The [Workbench module](../workbench/go.mod) consumes the client and the protocol. Neither imports `machine/` or pulls in its Docker Engine or chromedp dependencies. Existing Go callers can use aliases such as `machine.Command` and `machine.OperationRequest`.

The canonical machine-readable schema is checked in at [`api/v1/schema.json`](../api/v1/schema.json) and exposed programmatically via `v1.SchemaJSON()`. Shared protocol limits (`x-gam-limits`):

- File upload limit: 256 MiB (`268435456` bytes) by default, configurable up to 512 MiB (`536870912` bytes)
- Operation stdin input limit: 8 MiB (`8388608` bytes)
- Operation retained output limit: 8 MiB per stream (`stdout` / `stderr`)
- Per-command receipt output limit: 16 KiB (`16384` bytes) per stream per command (`max_command_result_output_bytes`)
- Single output chunk limit: 1 MiB (`1048576` bytes)
- Browser and desktop HTTP PNG screenshots have a shared 16 MiB limit (`v1.MaxScreenshotBytes`, `max_screenshot_bytes` = `16777216`). Both the server and Go client enforce it.

## JSON and file API

All routes below are relative to `/v1`. Non-2xx errors contain `code`, `message` and, when available, the observed operation `receipt`. Create may return `202` with a known container identity when the final inspect failed; inspect before assuming its state. Empty success bodies use `204`.

| Method | Route | Request / response |
|---|---|---|
| GET | /machines | `[]v1.Machine` with `backend`, `state`, `terminal`, `browser` and the legacy `desktop` flag. Use [desktop discovery](#negotiated-desktops) for negotiated sessions. |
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

### Conditional writes

| Operation | SHA-256 precondition | Go client |
|---|---|---|
| `PUT /machines/{id}/file?path=...` | The server reads `If-Match-SHA256` first. A missing or empty header falls back to the `if_match_sha256` query parameter. | `UploadChecked` sends a nonempty digest in the query and returns the byte count and digest. `Upload` skips the check. |
| `POST /machines/{id}/files/patch` | Set `if_match_sha256` in the JSON body. | `PatchFile` uses `v1.PatchFileRequest.IfMatchSHA256`. |

An empty effective value skips the check. Otherwise supply exactly 64 hex characters, case insensitive. Malformed hashes return `400 invalid_request`. A mismatch returns `409 conflict` with `file modified since last read (sha256 mismatch)`. A checked upload to a missing file also returns `409`. Successful writes return the published content's lowercase `sha256`. Native backends expose `UploadWithOptions` with `MaxBytes` and `IfMatchSHA256`. Container checks require a compatible GAM guest.

## Durable operations

| Method | Route under `/machines/{id}/operations/{op}` |
|---|---|
| PUT | Submit `v1.OperationRequest`; stable client-chosen ID |
| GET | Query actual `v1.OperationReceipt` |
| POST | `/cancel` (request physical process-group / Job Object termination) |
| GET | `/output?stream=stdout&offset=0&limit=32768` (`v1.OutputChunk`) |
| GET | `/events?stdout_offset=0&stderr_offset=0` (SSE `v1.OutputEvent`) |

The body of submission is `v1.OperationRequest` (aliased as `machine.OperationRequest`); output chunks carry base64 `data`, `next_offset` and `complete`. Nonzero command exit is an observed terminal failure, not an HTTP transport error. If transport fails after dispatch, use the same identity to query. Never invent a new ID and replay an uncertain operation. Local receipts bind to the workspace generation; the external `local` alias is stable across server restarts. Container receipts (`docker` and `wslc`) bind to the full machine ID and the actual running guest generation. Keep the guest running to access operation state.

Operation wire revision 2 accepts only `commands` (1 to 16 commands) with lowercase `args` and optional `dir`. Omitted or empty `dir` becomes `.` before policy evaluation and persistence. Singular `command`, alternate casing, duplicates, nulls and empty argument vectors are rejected. Interactive terminals retain their separate `command`. A batch runs sequentially, shares the retained output streams, and passes `input` only to its first command. By default, dispatch errors and nonzero exits stop the batch immediately; the receipt retains the first command's start time and the final executed command's exit code and signal. Set `continue_on_error: true` to execute the remaining commands after a nonzero exit or dispatch error. If any command fails, the overall receipt is `failed`, with the first failing command's nonzero exit code (or `1` when no exit code is available) and the first error message, if any. If all succeed, it is `succeeded` with exit code `0`.

Receipts include `results` for batches of more than one command, or whenever `continue_on_error` is true. Each entry records an executed command's zero-based `index`, terminal `state` (`succeeded`, `failed`, or `cancelled`), `started_at`, `finished_at`, optional `exit_code` (only if the process started), `signal`, `error`, `stdout`, `stderr`, and stream truncation flags. Dispatch errors use attempt timestamps. Unexecuted commands have no entry. Single-command requests with the default flag omit `results`. Each result captures up to 16 KiB per stream as valid UTF-8, discarding invalid byte sequences and an incomplete final character; `stdout_truncated` / `stderr_truncated` indicate output beyond that byte limit. Per-command capture does not reduce the separate retained output files or offset-based output API, which keep their existing 8 MiB per-stream limit.

Cancellation always stops the batch, including when `continue_on_error` is true. Optional `timeout_ms` is zero for no custom timeout or 100–600000 for one deadline covering the whole batch. Expiry records `failed` with `operation timed out`; explicit cancellation records `cancelled`. The interrupted command's result is `cancelled`. The complete batch, input, timeout, and `continue_on_error` flag participate in operation ID deduplication; changing any of them for the same ID returns a conflict.

SSE emits `output`, `receipt` or `error` events. Use each stream's `next_offset` after consuming its data; reconnect by specifying both offsets. Streams finish when the terminal receipt and retained output have been consumed, or an `unknown` receipt is observed with no more available output. The server does not maintain an event journal.

## Interactive terminals

`GET /machines/{id}/terminal` upgrades to an authenticated WebSocket; `Machine.terminal` advertises PTY capability. The first JSON message is `start` with positive `rows` and `cols`, and an optional `command`. An omitted command or empty argument vector selects an interactive shell in the workspace: local Windows prefers `powershell.exe` from PATH and falls back to `cmd.exe`; local Unix uses nonempty `SHELL` or `/bin/sh`; Docker and WSLC use `/bin/sh` with `Dir: "."`. Later client messages are `input` (base64 `data`), `resize` (`rows`/`cols`), or `close`. Server messages are `output` (base64 `data`), `exit` (`v1.ProcessResult`), or `error`. The Go Client owns the handshake and frame types (`v1.TerminalMessage`). Terminals are connection-scoped; unlike durable operations they are not resumed on reconnect. Disconnect closes the local PTY (Unix PTY or Windows ConPTY); a container guest (`docker` or `wslc`) receives a close request and has a 15-second control lease as a fallback for lost transport. Loss of a connection alone is not proof of physical cancellation. The guest reuses the same process supervisor and PTY as the local backend.

## Computer capabilities and remote mTLS

### Negotiated desktops

Select a running Machine first. `D` stands for `/v1/machines/{mid}/desktops` and `S` for `D/{sid}`. The same routes apply on Windows, Linux and macOS. `strict` requires an exact binding. Only `managed` with `isolated` requests an independent display and input domain. Use [the deployment and Go example](COMPUTER.md#run-a-private-desktop) to configure the target before discovery.

| Method and path | Result | Go SDK |
|---|---|---|
| `GET D?include=capabilities` | `200` with `desktops[]`, `capabilities[]` and, for interactive offers, `displays[]` | `Client.DiscoverDesktops` |
| `GET D` | `200` with the original `desktops[]` only | `Client.ListDesktops` |
| `POST D/strict` | `201` with a new `DesktopSession`, exact `bound`, frame geometry and initial `control` | `Client.OpenStrictDesktop` |
| `GET S/screenshot` | `200 image/png` for the full bound display | `StrictDesktop.Screenshot` |
| `GET S/snapshot` | `200` with windows or the requested window's controls | `StrictDesktop.Snapshot` |
| `POST S/actions` | `200` with a checked `DesktopActionResult` | `StrictDesktop.Action` |
| `POST S/control` | `200` with a new `DesktopControlResult` | `StrictDesktop.Control` |
| `DELETE S` | `204` after closing the session | `StrictDesktop.Close` |

Discovery inspects the selected Machine and filters driver offers through the target's live policy. It starts no app or display and sends no input. `Machine.desktop` describes the legacy route and can be false even when discovery returns offers. Only the expanded list includes `bound` for negotiated sessions. Both lists return `control.token` as `""` for negotiated sessions. On the current server only the plain list can expose a legacy guest token. An older server may ignore `include` and return that token on the wire. `DiscoverDesktops` redacts it. A list entry cannot replace a creation receipt.

#### Match one profile

Each candidate in `capabilities`, the caller's `require` and the session's `bound` use the same [DesktopProfile](../api/v1/desktop_strict.go). Match `target`, `inputPolicy` and any `appId` exactly. One candidate must cover **all** requested observations and action specifications. Never combine candidates, infer a key or treat an omitted parameter as a wildcard. An offer may be larger than the request. `bound` must equal `require` as sets, with no additions or omissions. A new task requiring a different binding needs a new negotiation.

| Target and input policy | Required selection | Allowed observations and input |
|---|---|---|
| `managed` + `isolated` | Full container ID, exact approved `appId` in `require`, top-level `width` 320–1920 and `height` 200–1080. Omit `displayId`. | New private app. Require `screenshot`. Bind only offered frame left clicks, `type` and individual keys. |
| `interactive` + `read_only` | `local` and one top-level `displayId` from discovery | Explicit subset of `windows`, `tree`, `screenshot`. Send `"actions":[]`. No write lease, input listener, hotkey, transfer or upgrade. |
| `interactive` + `targeted` | Same explicit display, then select a window and element | Require `windows` and `tree`. Only `invoke` and `set_value` with `mode:"accessibility"`. The app may raise a window or open a dialog. |
| `interactive` + `shared` | Same explicit display and consent to use the user's keyboard, pointer and focus | Require `screenshot`. Only offered frame left clicks, `type` and individual keys. Physical takeover can interrupt input. |

All interactive requests omit `appId`, `width` and `height`. They operate on the existing desktop. `observations` is nonempty and `tree` requires `windows`. `actions` is mandatory and must be nonempty for writable profiles. Repeat neither observations nor specifications. Request each key separately, for example `{"kind":"key","key":"enter"}`. Click requires `{"kind":"click","coordSpace":"frame","button":"left"}`. Use only the parameters for that kind. See [profile validation and matching](../api/v1/desktop_profile.go) and [input validation](../api/v1/desktop_input.go).

For example, to inspect windows and controls on an authorized `local` desktop, replace `d1` with a discovered ID and digest the resulting body. This request excludes screenshots and all input.

```json
{"displayId":"d1","require":{"target":"interactive","inputPolicy":"read_only","observations":["windows","tree"],"actions":[]}}
```

#### Create and verify

Send one `Content-Digest` on `POST D/strict` only. Compute `sha-256=:<standard padded base64 of SHA-256>:` over the exact transmitted bytes including whitespace. The [RFC 9530 digest](https://www.rfc-editor.org/rfc/rfc9530.html#section-2) detects accidental body changes. Authorization and route integrity still depend on the target and transport. Use `v1.EncodeDesktopJSON` and `v1.DesktopContentDigest` on the same byte slice. This excerpt uses the [minimal Tk grant](COMPUTER.md#run-a-private-desktop) and a one-line body without a trailing LF. It omits authentication and transport headers.

```http
POST /v1/machines/{mid}/desktops/strict HTTP/1.1
Content-Type: application/json
Content-Digest: sha-256=:HUkPMRPCBQVnxHHArjKsC9AWcCqa2kWxNbkKMSxp4zw=:

{"width":800,"height":600,"require":{"target":"managed","inputPolicy":"isolated","appId":"gam.fixture.editor","observations":["screenshot"],"actions":[{"kind":"type"}]}}
```

The [strict decoder](../api/v1/desktop_json.go) rejects empty or malformed bodies, `null`, missing fields, unknown names, case variants, duplicate keys and extraneous arguments. Send UTF-8 JSON, no content encoding, trailers or query on writes. Put each desktop header only on its designated request. Bad syntax or digest yields `400 invalid_request`. Bodies over 12 MiB yield `413 too_large`. Denied grants or credentials can yield `403 denied`. An unsupported combination such as `interactive` + `isolated`, an absent display or a missing capability yields `409 capability_unavailable` when authorization permits the check. Admission limits return `409 conflict`.

The server matches before launch, verifies live resources before registration and cleans up mismatches. `OpenStrictDesktop` repeats discovery immediately before creation and returns a handle only on a complete, matching `201`. Verify a new `id`, exact `machine_id`, `kind:"desktop"`, future RFC 3339 `expires_at`, `bound`, `displayId`, `width`, `height` and, for interactive targets, the mapping selected at discovery. Writable sessions start with `control.mode` and `controlOwner` set to `agent`, a nonempty `control.token`, `controlEpoch:1` and `observationNeeded:true`. Read-only sessions return `"control":{"mode":"read_only","token":""}` and omit `controlOwner`, `controlEpoch` and `observationNeeded`.

The current service allows one desktop per Machine across both creation routes and eight combined Browser and Desktop sessions. The desktop deadline is 30 minutes from admission rounded down to the whole second in `expires_at`. Startup counts toward this limit. Policy expiry or withdrawal can end a session earlier. Startup has a 30-second deadline, desktop actions have 20 seconds and negotiated transfers have at most 5 seconds to stop previous input, confirm release and revalidate the binding.

#### Closing and failed creation

Close a confirmed session once using `DELETE S` with no body, query or desktop-specific header. The service Bearer is still required. After matching the Machine, kind and session, the server cancels the session before waiting for the admission lock. A `204` confirms closing the session. The Machine and workspace remain. A failed close or startup rollback on either desktop route yields `503 outcome_unknown` with `retry:false` when the server can still send an error. The server retains the first cleanup error for `Server.Close`. A missing list entry alone cannot prove cleanup.

If the server detects a failed write, short write or flush failure while returning a negotiated `201`, it revokes and retires that exact session. The status may already be on the wire. Successful writes and flushes cannot establish receipt downstream. On an incomplete creation response the SDK returns no handle. On a lost close response it never resends `DELETE`. Follow [the reconciliation rules](#delivery-and-transport-failures).

#### Observe before each action

For either writable owner, send exactly one `X-Desktop-Control-Token` with the current token on each observation. Omit it on read-only sessions. Never put credentials in a URL. Check the PNG or JSON and the `X-Desktop-Observation-Id`, `X-Desktop-Display-Id`, `X-Desktop-Width` and `X-Desktop-Height` headers. Check any display dimensions and scale against the binding. For snapshots also compare the JSON `observationId`, display and control state. Discard inconsistent or stale responses.

The display ID and frame dimensions are fixed at creation. The top-level `displays` in discovery describes interactive targets only. A private session may omit its optional `displays` even if an interactive display has the same ID. The [SDK](../client/desktop_strict.go) retains the first validated origin, DPI and scale as these become available from the session, refreshes or observations. A scale header alone establishes no origin. Zero is a valid coordinate. Missing optional values cannot erase earlier evidence. A conflicting mapping invalidates the observation even if the ID and dimensions match. After a failed `Refresh`, confirm the binding with a successful refresh before further input or close.

- For `click`, `type` and `key`, get a fresh screenshot. The only optional query is the already bound `displayId`. No crop, rescaling or screen switching is available. Coordinates are integer frame pixels from `(0,0)` through `(width-1,height-1)`. Use the returned frame, including on Retina displays.
- To read a tree, list windows with an empty snapshot query. Then request `?includeTree=true&windowId=<encoded-id>` using the selected ID. Optional filters are `role`, `name`, `automationId`, `maxDepth` (1–12) and `maxElements` (1–300). There is no title or active-window default. For `targeted`, use `windowId`, the latest `ref`, `mode:"accessibility"` and an action the enabled element advertises. `set_value` requires a writable field. Password values are suppressed. Password, off-screen and partially clipped elements are ineligible. Never substitute a coordinate click or a screenshot for a failed tree read.
- Only `type` and `set_value` take `text`. Supply at most 4096 UTF-8 bytes without NUL. Omission differs from an explicit empty string. `shared` rejects empty text and control characters. Use an offered key for Enter. The Go fields `X`, `Y` and `Text` are pointers to preserve explicit zero and empty values.

After observing frame `o1` with token `t1` at epoch 1, the minimal Tk session can send this body to `POST S/actions`. A click would need an additional grant and a matching binding.

```json
{"kind":"type","text":"GAM 测试 1\n",
 "control_token":"t1","expectedEpoch":1,"observationId":"o1"}
```

The server checks the token, epoch, binding and observation together, consumes the observation once and rechecks the current target before each batch. An observation belongs to its session, instance, control generation, display mapping and observed targets. A newer observation, submitted action, handoff, lock or invalidation makes old frames and refs unusable. On `409 observation_required` observe again. On `409 element_stale` list and select again. On `409 desktop_locked` wait for recovery and recheck. Loss of authority, runtime identity, isolation evidence or the bound display stops the session. Never select the first available screen as a replacement.

#### Signed control and recovery

`POST S/control` requires the service Bearer and one `X-Desktop-Control-Authorization`. An operator signs the UTF-8 bytes of the five fields below, joined with LF and **no final LF**. Substitute the exact Machine ID, session ID, requested owner and **current** unsigned decimal epoch. Use Ed25519 and padded standard base64 for the signature. `client.SignDesktopControl` implements this format. The private key stays with the operator.

```text
gam.desktop.control.v1
{mid}
{sid}
{owner}
{expectedEpoch}
```

1. Sign for `manual` at epoch 1 and submit `{"owner":"manual","expectedEpoch":1}`. A claim needs no previous token. The target revokes the previous token, cancels queued and active input, waits for stop and key/button release, then rotates the token and increments the epoch. Unconfirmed stop or release freezes input and terminates the session.
2. Check the `200` receipt for the same `id`, `mode` and `controlOwner` equal to `manual`, `controlEpoch:2`, a fresh top-level `token` and `observationNeeded:true`. Take a new observation before manual input.
3. To hand back, sign for `agent` at epoch 2. Submit `{"owner":"agent","expectedEpoch":2,"control_token":"t2"}` with the **current manual token** in place of `t2`. Verify the new agent token and epoch 3, then observe again. `mode` is invalid in negotiated control requests.

The server watches an in-flight manual observation, action or transfer through the response flush. On a detected disconnect, write or flush failure it revokes the matching manual token and epoch. This includes a failed reply to a rejected handback or reclaim carrying the current credential. An invalid signature alone does not revoke the holder's authority. After confirming stop and release the server advances the epoch and leaves `manual` without a token. A late failure cannot revoke a newer grant. Ordinary HTTP completion and an idle client going away are not disconnect signals. Trusted physical takeover on `shared` can also revoke control without issuing a token.

For a lost token or takeover, call `StrictDesktop.Refresh` on the original handle. Verify the binding and sign a fresh `manual` claim at the reported epoch, even if the owner is already `manual`. It rotates credentials again. Handback always requires separate authorization. Refresh clears the local observation and cannot recover tokens. After an uncertain transfer the SDK blocks further control and input until refresh confirms a newer epoch. If the epoch has not advanced, keep the handle paused.

#### Delivery and transport failures

| Receipt | Meaning and caller action |
|---|---|
| `200`, `delivery:"verified"` | The target effect was read back. Check any separate business outcome independently. |
| `200`, `delivery:"unverified"` | Input was dispatched. Observe the effect before deciding what to do next. |
| Error with `delivery:"not_delivered"` | Explicit proof of rejection before dispatch. Correct the cause and re-evaluate the task against a new observation. |
| `503` with `code:"outcome_unknown"` and no `delivery`, an action error without proof of non-delivery, or a lost or invalid mutation receipt | Some or all effects may already have happened. Inspect state. Never replay. |

These receipts carry `retry:false` when available. A successful action also requires `ok:true`, `method` (`input` or `accessibility`), matching owner, epoch, display and dimensions, and `observationNeeded:true`. A timeout, ambiguous failure, truncated reply or legacy `204` after a negotiated action cannot prove non-delivery. The [SDK](../client/desktop_http.go) exposes `errors.Is(err, client.ErrDesktopOutcomeUnknown)`. For uncertain creation or close, query discovery and reconcile known resources. Do not adopt or delete by guess, create again, repeat a transfer or resend input. An interrupted long input can leave a prefix in the application.

Use HTTP for every negotiated session, including over [mTLS](COMPUTER.md#explicit-trusted-node-transport) and the [reverse tunnel](#outbound-reverse-tunnel-gam-connect). Preserve method, full path and query, exact body, digest, desktop headers, response status and observation metadata. Never recompute a digest after forwarding changes. Tunnel Bearer replacement supplies no operator signature. Refuse redirects, route rewrites and automatic retries. The SDK uses a fresh HTTP/1 connection per negotiated exchange. Screencasts are refused before direct upgrade or tunnel `ws_ready` for every negotiated session.

### Browser and legacy desktop compatibility

The original `POST /machines/{id}/browsers` and `POST /machines/{id}/desktops` remain available under their grants. Both accept an empty body. Negotiated desktop creation always requires `require` and the digest. The following requests go to the session's `/control` endpoint. Both `agent` and `manual` are valid values.

| Surface | Request | Go client | Action success |
|---|---|---|---|
| Local Chromium | `{"owner":"manual"}` | `BrowserControl` | `200` with `v1.BrowserActionResult` |
| Windows/macOS host desktop (`--allow-host-desktop`) | `{"owner":"manual"}` | `DesktopControl` | `200` with `v1.DesktopActionResult` |
| Linux container desktop | `{"mode":"manual"}` | `TransferDesktopControl` | `204` with no body. Supply the current `control_token` in the request. |

The legacy desktop handler accepts either field for compatibility and rejects conflicting nonempty values. Of these three surfaces only container desktop actions require the token. For browser `fill` and `type`, `v1.BrowserAction` declares `Clear *bool`. Omitting `clear` selects replace for `fill` and append for `type`. Explicit `true` replaces and `false` appends for either action.

On the current server the legacy guest returns `200` with `mode` and `token` on each explicit transfer, including a claim for the same mode. It requires no operator signature, epoch or observation ID. A detected interruption of a manual action or failure to deliver its reply or the manual grant revokes that generation, cancels queued input and leaves `manual` with an empty token after confirmed release. Use a new explicit transfer to regain control. See [legacy guest recovery](COMPUTER.md#linux-container-desktop). A `204` action receipt carries no effect verification. A `204` for a negotiated action is an unknown outcome.

The creation route fixes the session rules. `POST D` rejects negotiation fields and `Content-Digest`. Old and negotiated action and transfer formats are mutually rejected. Read-only sessions reject both formats. An old service such as `a60289a` may ignore `include` and return only `desktops`. The new SDK treats that as zero candidates. It never retries `POST D/strict` as `POST D`, including after a server change between discovery and creation. Without a policy file the target preserves legacy rules and publishes no negotiated offers. With a policy file, even legacy access requires an explicit grant. See [desktop policy](COMPUTER.md#desktop-policy).

See [COMPUTER.md](COMPUTER.md) for observation requirements, Windows UI Automation, macOS Accessibility and desktop permissions, screencasts, and private-node mTLS (`--tls-cert`, `--tls-key`, `--client-ca`).

## Deployment and compatibility

Run a native GAM binary on macOS, Linux, or Windows 10/11 (`amd64` verified natively on Windows 11). Keep the token and TLS private keys private (Unix mode `0600` or Windows owner + protected DACL), configure a trusted workspace, and keep the state directory outside it. For container Machines, explicitly configure a persistent `--docker-scope` and a preloaded GAM guest image allowlist:

- **Docker Engine (`--container-runtime docker`, default):** enforces `no-new-privileges`, cgroup `pids.max`, and no swap; workspaces have no hard disk quota.
- **Windows WSLC (`--container-runtime wslc`, Windows 11 with `wslc >= 2.9.3`):** requires no Docker Desktop and supports OS-enforced hard disk quotas on workspaces via `--wslc-workspace-vhd-bytes` (`vhd` volume driver). Under WSL2 kernel `6.18.58.1-1`, `memory.swap.max` remains `max`. **PID limits are unsupported:** root bypasses `RLIMIT_NPROC`, so startup fails unless the operator explicitly passes `--wslc-allow-unbounded-pids` (`WSLCOptions.AllowUnboundedPids`). This compatibility mode accepts unbounded processes; an explicit `pids_limit` in a creation request is still rejected rather than ignored. Use Docker for enforced PID limits. All guest-managed service paths (`gam serve` files/operations/PTY/desktop) enforce Linux `PR_SET_NO_NEW_PRIVS` across all worker OS threads via `GAM_GUEST_NO_NEW_PRIVS=1` (direct CLI `WSLC.Run` bypasses `gam-guest` and runs with `NoNewPrivs=0`).

Plain HTTP listeners remain loopback-only. Explicit private-node mutual TLS is available with operator-managed certificates, or a trusted external access layer can forward the loopback connection. For outbound enrollment behind NAT, see `gam connect` below. Do not place an untrusted workload in the operator's native environment. Same-identity guest state is not an adversarial audit log.

The sample `deploy/gam.service` is a systemd user unit using `KillMode=process` so durable workers survive HTTP service restarts. On Windows, `deploy/install-gam-task.ps1` registers an equivalent current-user logon Scheduled Task and passes `--detach-console` by default; `-ShowConsole` keeps the console window. Detached Operation workers break away from the caller Job when permitted. Use Operation cancellation for active tasks; host shutdown or loss of a worker can leave an `unknown` outcome.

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

On systemd, launchd and Windows Task Scheduler the managed process runs
`gam daemon run --config FILE`. The owner-only configuration file and service
definition must be outside the machine workspace. Service definitions do not
duplicate runtime settings or policy paths in their command line.

Both `daemon install` and `connect --daemon` update only the explicitly supplied
settings. Repeating a list flag replaces that entire saved list; e.g.
`--browser-origin=` clears the saved origins. Use `--flag=false` to revoke a
boolean option and `--desktop-policy-file=` to clear a policy path. The merged
configuration is validated before pairing or changing the service.

For the [Windows Workbench](../workbench/README.md#本机发现与管理状态), open
PowerShell in the extracted bundle and run
`.\gam.exe connect --local-only --workspace DIR`. Keep the terminal open and
launch `gam-workbench.exe`. By default the Workbench discovers
the service in `os.UserConfigDir()/gam` at startup. For a custom `--state-dir`,
open “连接” and use “选择目录…” or enter the same absolute path. Click
“重新发现本机 GAM” to verify the current entry even before saving it. This also
works if the service starts later or startup discovery is off. No manual token
entry is needed. Service installation and start/stop/restart remain CLI actions.

“保存偏好” saves only `state_dir`, `auto_discover` and `refresh_seconds` to the
private per-user file `os.UserConfigDir()/gam-workbench/preferences.json`.
The interval takes effect immediately. “恢复默认” saves an empty path (default
directory), startup discovery enabled and a 5-second interval. Neither action
replaces the current connection or runs discovery.

Local-only uses the same authenticated loopback API, trusted workspace,
operation workers, private `management.json`, and `local-management-token` as
normal connect. It never reads or creates tunnel credentials and reports
`tunnel_state: stopped`. `--local-only` cannot be combined with `--pair` or
`--server`. To opt in to Gaoge later, explicitly pair and reinstall the
background service with `gam connect --local-only=false --server URL --pair TOKEN --daemon`;
this deliberately switches the saved service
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

On Windows, `gam daemon run` detaches a console window it exclusively owns at
startup while preserving a shared interactive terminal when invoked directly.
The `Interactive` logon task therefore runs without leaving a console window
open. Daemon control commands run `powershell.exe` and `schtasks.exe` without
creating a console window.

The local listener alone handles `POST /v1/management/shutdown`; the tunnel's
core handler returns 404 for it. The request requires the private local bearer
token, no browser Origin, and `X-GAM-Instance-ID`, `X-GAM-PID`, and
`X-GAM-Started-At` (RFC3339Nano) matching the authenticated status snapshot.
Mismatch returns 409 without stopping anything. Windows stop disables only the
saved task, sends this instance-bound shutdown request, and waits for its task
instances to exit; it returns an error if shutdown cannot be verified. It does
not terminate process names, PID trees, or detached operation workers.

`--state-dir` defaults to `gam` under the OS user configuration directory and must be private and outside the workspace. When `--workspace` is omitted, `connect` uses the current directory. If that would include the state directory, it tries `gam-workspace` under the user's home directory. `--credentials-file` defaults to `<state-dir>/tunnel-credentials.json` with keys `serverURL`, `nodePublicID`, `tunnelToken`, and `tunnelPath`. Credentials are synced and atomically saved with Unix mode 0600 or a protected Windows owner DACL. An explicit `--server` on restart must match the saved origin. Pair explicitly to change servers. `--name` is sent only during pairing.

`gam connect` also starts one authenticated local management listener using the same `server.Server` instance as the outbound tunnel (or as the entire local-only service). `--local-listen` accepts only a literal loopback IP and numeric port, including port `0`; it defaults to `127.0.0.1:0` so it does not collide with `gam serve`. The selected address is recorded in the private `<state-dir>/management.json` discovery file. That versioned file contains `version`, `instance_id`, `pid`, `process_running`, `local_api {listening,address}`, `tunnel_state`, `started_at`, and `updated_at`; it never contains the outbound tunnel token. The separate private `<state-dir>/local-management-token` file holds the persistent local bearer credential. Both files use the existing private atomic-write checks. A process crash leaves the last snapshot as historical; `gam daemon status` labels it unverified unless it can authenticate to the saved loopback address and match the instance identity.

Authenticated `GET /v1/management/status` returns `v1.ConnectStatus` when the connect status provider is configured. `process_running`, `local_api.listening`, and `tunnel_state` are independent facts. Tunnel states are `connecting`, `connected` (only after the WebSocket handshake), `disconnected` (after loss before reconnect), and `stopped` (local-only mode or cancellation/shutdown).

The Go client exposes `Client.ManagementStatus(ctx)` through its normal bearer
request path. Non-2xx responses return `*client.APIError`. Workbench discovery
checks the private state directory and uses `connectstate.LoadRuntime` for
`<state-dir>/management.json` and `connectstate.LoadToken` for
`<state-dir>/local-management-token`. It requires version 1, a running process,
a listening literal loopback IP with a nonzero port, and an authenticated live
response matching `instance_id`, `pid`, `started_at` and the saved listener
address. Failed verification leaves any current connection in place. Discovery
never reads `<state-dir>/tunnel-credentials.json`. The Workbench keeps the token
in the session profile and excludes it from `ProfileInfo`, UI snapshots, logs
and preferences. Remote profiles require manual configuration over HTTPS.

Each [Workbench refresh](../workbench/README.md#监控与刷新) reads
`GET /v1/management/status` and `GET /v1/machines` concurrently. Refreshes run
one at a time and publish a single result after both requests finish. The interval
can be 2, 5, 10, 30 or 60 seconds. Manual mode (`0`) disables periodic reads
but still refreshes on connection, after machine actions and on `Ctrl+R`.
If one request fails, the monitor shows a partial failure and the successful
result. Each failed or partially failed refresh counts once toward consecutive
failures. A successful pair resets the count even if the tunnel reports
`stopped`. History holds the last 30 completed refreshes in memory for the
current connection. Replacing or ending the connection clears that history
and discards late results.

Pairing posts `pairingToken`, optional `name`, `hostname`, host `os`, `arch`, `defaultShell`, configured `backends` and current `machines` to `/api/v1/machines/tunnel/pair`. Each machine reports its identity, backend, state and capabilities. The Gaoge `data` envelope supplies the node identity, tunnel token, and connection path. The client then opens WSS using `Authorization: Bearer <tunnelToken>` and `X-GAM-Node-ID`. HTTP/WS requires a literal loopback address or explicit `--allow-insecure-http` for testing. Pairing never follows redirects.

The frozen v1 tunnel transports `req_start`, `req_end`, `req_cancel`, `res_start`, and `res_end` as JSON WebSocket text messages with camelCase `streamID`. Binary messages use kind 1 (request) or 2 (response), a big-endian uint16 stream-ID byte length, the UTF-8 stream ID, and at most 64 KiB of raw body payload. Up to 64 concurrent HTTP streams dispatch directly to the GAM handler with a fresh internal bearer token. Request bodies stream through independent pipes; response writes and flushes stream immediately, and `res_end` preserves declared trailers, including `Gam-Error`. Each request queue holds up to 128 chunks (at most 8 MiB); a full queue applies up to 100 ms of backpressure before cancelling that stream, allowing cancellation and other streams to continue. WebSocket writes are serialized, with Ping/Pong keepalive and capped reconnect backoff from 1 to 30 seconds. Disconnect cancels active requests; reconnect never replays them. Ctrl+C cancels the tunnel and its active handlers.

Tunnel v2 adds optional duplex streams on the same connection without changing any v1 HTTP/SSE frames. Control messages are JSON text frames:

| Direction | Type | Fields |
|---|---|---|
| Backend → GAM | `ws_open` | `streamID`, `path`, optional `headers` (HTTP header arrays) |
| GAM → Backend | `ws_ready` | `streamID`, `status: 101` |
| Either | `ws_close` | `streamID`, WebSocket close `status`, optional public `error` |

Duplex payloads use `[kind: 1 byte][streamIDLen: uint16 BE][UTF-8 streamID][payload]`. Each payload is one complete WebSocket message, including empty messages, up to 2 MiB (`MaxWebSocketMessageBytes`). The 64 KiB chunk limit applies to HTTP bodies.

| Kind | Direction | WebSocket payload |
|---|---|---|
| 3 | Backend → GAM | Text |
| 4 | Backend → GAM | Binary |
| 5 | GAM → Backend | Text |
| 6 | GAM → Backend | Binary |

GAM checks the target before `ws_ready`. Supported duplex routes under `/v1/machines/{id}` include the following.

| Route | Behavior |
|---|---|
| `/terminal` | Send JSON `start` in kind 3. Replies use kind 5. Normal exit sends `exit` before `ws_close` with status 1000. |
| `/browsers/{session}/screencast` | Live browser session with JSON state, gestures, frames and control commands. |
| `/ports/{port}` with optional path | Local Machine preview. GAM connects to the loopback WebSocket upstream before accepting the stream. |

HTTP and duplex streams share a 64-stream limit and a stream-ID namespace. Each duplex stream queues up to four incoming messages and allows 100 ms for a full queue to drain before cancelling the stream. Invalid or unsupported paths close their stream with status 1008. Capacity rejection uses 1013, invalid text or terminal JSON uses 1007, and unexpected handler failures use a sanitized 1011 error. Disconnect cancels the streams. Reconnection never replays terminal input.

Embedding applications may set `tunnel.Config.WSHandler`. Otherwise GAM detects `TunnelWSHandler` on `Config.Handler`. `TunnelWSConn.Ready` accepts the stream, and its message methods preserve text/binary message boundaries. A handler must honor its context. `Close` unblocks reads, and returning from the handler completes the `ws_close` exchange.
