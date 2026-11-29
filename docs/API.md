# Machine Service v1

GAM serves a single trusted operator. Plain HTTP accepts literal loopback addresses only. An explicitly configured private listener can use mutual TLS with operator-managed certificates; see COMPUTER.md. Every API request (including WebSocket upgrade) requires an Authorization: Bearer token from the configured private token file. GET /healthz only returns readiness. There is no browser-origin support or public multi-tenant boundary.

The service binds one explicitly configured local workspace under the ID local and/or a Docker scope. Scoped Docker resources persist in Engine labels; the scope and preloaded image allowlist are startup configuration. Full container IDs and scoped volume names are required; callers cannot select a daemon, host path, bind mount, or unrestricted image. The operator retains control of the Docker daemon. The HTTP service adds no Agent execution state, database or scheduler.

## JSON and file API

All routes below are relative to /v1. Non-2xx errors contain code, message and, when available, the observed operation receipt. Create may return 202 with a known container identity when the final inspect failed; inspect before assuming its state. Empty success bodies use 204.

| Method | Route | Request / response |
|---|---|---|
| GET | /machines | Machine list |
| POST | /machines | CreateMachine / Machine (Docker only) |
| GET | /machines/{id} | Machine |
| POST | /machines/{id}/start or /stop | Docker lifecycle |
| DELETE | /machines/{id} | Remove stopped Docker machine; retain workspace |
| GET, POST | /workspaces | List or allocate a workspace |
| DELETE | /workspaces/{id} | Remove unused scoped Docker workspace |
| GET | /machines/{id}/files?path=. | Directory entries |
| GET, PUT, DELETE | /machines/{id}/file?path=relative | Download / upload / remove |
| POST | /machines/{id}/directories?path=relative | Create directories |

Uploads are bounded by the existing 64 MiB File API. Download streams bytes; the Go Client checks the Gam-Error trailer for failure after the response started. Generic Linux images can run using the direct CLI; service file, operation and terminal functionality requires a compatible GAM guest. Rebuild older guest images before using PTY.

## Durable operations

| Method | Route under /machines/{id}/operations/{op} |
|---|---|
| PUT | Submit OperationRequest; stable client-chosen ID |
| GET | Query actual receipt |
| POST | /cancel (request physical process-group termination) |
| GET | /output?stream=stdout&offset=0&limit=32768 |
| GET | /events?stdout_offset=0&stderr_offset=0 |

The body of submission is machine.OperationRequest; output chunks carry base64 data, next_offset and complete. Nonzero command exit is an observed terminal failure, not an HTTP transport error. If transport fails after dispatch, use the same identity to query. Never invent a new ID and replay an uncertain operation. Local receipts bind to the workspace generation; the external local alias is stable across server restarts. Container receipts bind to the full machine ID and the actual running guest generation. Keep the guest running to access operation state.

SSE emits output, receipt or error events. Use each stream's next_offset after consuming its data; reconnect by specifying both offsets. Streams finish when the terminal receipt and retained output have been consumed, or an unknown receipt is observed with no more available output. The server does not maintain an event journal.

## Interactive terminals

GET /machines/{id}/terminal upgrades to an authenticated WebSocket; Machine.terminal advertises PTY capability. The first JSON message is start with command, rows and cols. Later client messages are input (base64 data), resize (rows/cols), or close. Server messages are output (base64 data), exit (ProcessResult), or error. The Go Client owns the handshake and frame types. Terminals are connection-scoped; unlike durable operations they are not resumed on reconnect. Disconnect closes the local PTY; a Docker guest receives a close request and has a 15-second control lease as a fallback for lost transport. Loss of a connection alone is not proof of physical cancellation. The guest reuses the same process supervisor and PTY as the local backend.

## Deployment and compatibility

Run a native GAM binary on macOS or Linux. Keep the token private, configure a trusted workspace, and keep the state directory outside it. For Docker, explicitly configure a persistent scope and a preloaded GAM guest image. Plain HTTP remains loopback-only. Explicit private-node mutual TLS is available with operator-managed certificates, or a trusted external access layer can forward the loopback connection. Automatic remote enrollment is not provided. Do not place an untrusted workload in the operator's native environment. Same-identity guest state is not an adversarial audit log.

The sample deploy/gam.service is a systemd user unit. It uses KillMode=process because durable workers should survive HTTP service restarts. Use Operation cancellation for active tasks. Other service managers must likewise preserve intentionally detached workers; host shutdown or loss of a worker can leave an unknown outcome.
