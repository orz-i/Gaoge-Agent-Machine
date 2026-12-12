# Computer capabilities (M4)

Browser and Desktop are ephemeral resources of a running Machine. The
existing Server/Client and Machine Core remain responsible for identity,
authorization and physical operations. The service stores live session
handles only. A session expires after 30 minutes, may be explicitly closed,
and is reclaimed on service shutdown; stopping/removing a container closes
its registered desktop. Graceful service shutdown and desktop expiry close the
owned graphical process before cancelling its PTY; abrupt transport loss uses
PTY termination and may leave scratch files until the Machine is stopped.
No operation is replayed to restore these sessions.

## Browser

With a local workspace, `gam serve` and `gam connect` automatically discover
Chrome, Edge, Chromium, or Brave. `GAM_BROWSER_EXECUTABLE` takes precedence over
installed browsers; `--browser-executable` selects an explicit absolute path.
`--disable-browser` disables discovery and sessions, and cannot be combined
with `--browser-executable` or `--browser-origin`. Discovery failure leaves
browser support disabled. An explicit origin requires a discovered or selected
browser. Each session uses a new temporary profile.

By default, requested HTTP(S) URLs may target public unicast addresses,
`localhost`, or literal loopback IPs. Private, link-local, metadata, unspecified,
multicast, and CGNAT addresses are rejected. Domain resolution has a three-second
limit and every returned address must be public; a domain resolving to loopback
is rejected. Repeat `--browser-origin` to replace this policy with an exact
origin allowlist (including scheme and explicit port). Credentials in URLs are
always rejected. `about:blank` is always permitted. This checks requested
navigation, not redirects or subresources; it is not a network sandbox.

Routes, relative to /v1:

- POST /machines/{id}/browsers: create a session with an optional
  `{ "url": "http://localhost:3000", "width": 1280, "height": 800 }` body.
  Empty bodies are accepted. Returns `201` with the computer session fields
  plus `url`, `title`, `controlOwner`, `controlEpoch`, `observationNeeded`, and
  `viewport`. Width accepts 320–2560 and height accepts 240–1600.
- GET /machines/{id}/browsers: `{ "browsers": [...] }` with the same session fields.
- GET /machines/{id}/browsers/{session}/page: URL, title, visible text.
- GET /machines/{id}/browsers/{session}/snapshot: bounded visible interactive
  elements, bounding boxes, `e1`… refs, and up to 8000 characters of text.
  Password input values are omitted. Refs expire on navigation, control transfer,
  resize, or the next snapshot.
- POST /machines/{id}/browsers/{session}/actions: navigate, back, forward, reload,
  click, fill, type, press, scroll, hover, select, and bounded wait. Targets accept
  a snapshot `ref`, CSS `selector`, or `x`/`y`. Returns `200` with `ok` and the
  current URL, title, owner, epoch, observation flag, and viewport.
- GET /machines/{id}/browsers/{session}/screenshot: PNG.
- POST /machines/{id}/browsers/{session}/control: `{ "owner": "manual" }` or
  `{ "owner": "agent" }`; returns `id`, `controlOwner`, `controlEpoch`, and
  `observationNeeded`.
- GET /machines/{id}/browsers/{session}/screencast: authenticated WebSocket.
- DELETE /machines/{id}/browsers/{session}: close.

Control starts with the agent at epoch 1. Each ownership change increments the
epoch, cancels active input, fences queued input, and requires a fresh observation.
Agent mutations while manual control is active return `409 manual_control`.
After handback, click/fill/type/press/scroll/hover/select and history mutations
return `409 observation_required` until a successful snapshot, screenshot, or
page read. Read-only observations remain available during manual control but
do not acknowledge handback. `PageInfo` and streamed frames never acknowledge
an observation. Explicit navigation and read-only waits may run after handback
without acknowledging it; navigation still requires agent ownership.

Multiple viewers share one JPEG stream with an independent latest-frame queue
per viewer. `state` and `frame` messages include `controlEpoch`,
`observationNeeded`, and `viewport`. `gesture` messages carry the action lifecycle
(`target`, `dispatched`, `completed`/`failed`), target point/bounds, and safe hints;
labels never contain typed text or form values. Commands include `control`,
`mouse` (click count and modifiers), `key` (code, text, modifiers, press), `paste`
(up to 16 KiB, including composed CJK input), `navigate`, `history`, and `resize`.
`ack` is accepted without a response and JSON `ping` returns `pong`.
`input_rejected` errors have `fatal: false` and keep the socket open.

## Desktop

Container desktop support requires a dedicated GAM Linux guest with a private X display.
Build the image using `scripts/build-desktop.sh` (Unix) or
`scripts/build-desktop.ps1` (Windows Docker Desktop) and configure it in the
Machine Server's image allowlist. Desktop sessions are wired through the shared
container backend (`docker` verified on macOS, Linux, and Windows Docker
Desktop; `wslc` shares the same `StartDesktop` guest transport wiring, pending
dedicated WSLC desktop-image validation). The Machine's desktop capability is
advertised through its v1 resource description. Screenshots are bounded PNG
snapshots; input is restricted to bounded pointer click, text and ordinary
key operations. The private display is not the host user's desktop and no
VNC port is published. The initial graphical application is a small Tk editor
with a private temporary draft; the ordinary GAM terminal remains separate.
General application launching and a full desktop window manager are deferred.

- POST /machines/{id}/desktops: create a bounded desktop (width/height).
- GET /machines/{id}/desktops/{session}/screenshot: PNG.
- POST /machines/{id}/desktops/{session}/control: transfer between agent
  and manual mode; returns a new single-writer control token.
- POST /machines/{id}/desktops/{session}/actions: requires the current token.
- DELETE /machines/{id}/desktops/{session}: close.

Both modes are authorized by the existing operator identity; the control token
serializes input ownership rather than creating a second identity or
permission system. Control transfer invalidates the previous token. A trusted
client may display screenshots and issue input through the Go Client. This
increment does not ship a GUI viewer or video stream.

### Windows host desktop (Phase 1)

`gam serve --allow-host-desktop` and `gam connect --allow-host-desktop` enable
preview and control of the current interactive Windows desktop. The flag defaults
to false and persists with `gam daemon install` or `gam connect --daemon`.
Session 0 and locked or secure desktops are unavailable. Linux and macOS keep
host desktop support disabled. Capture and input use pure Go and Win32, with
`CGO_ENABLED=0` and no additional dependencies.

Routes use the same `/v1/machines/local/desktops` prefix:

- `POST` opens with optional `{ "displayId": "display-1", "width": 1280,
  "height": 800 }`; image bounds preserve aspect ratio without changing monitor
  settings. `GET` lists live sessions as `{ "desktops": [...] }`.
- `GET /{session}/snapshot` returns displays, active window and up to 40 visible
  windows with bounds, PID and process name. `GET /{session}/screenshot` returns
  PNG and `X-Desktop-Width`, `X-Desktop-Height`, `X-Desktop-Display-Id` headers.
  An optional `?displayId=display-2` captures another display.
- `POST /{session}/control` accepts `{ "owner": "manual" }` or
  `{ "mode": "agent" }`. Results include the legacy mode/token plus current
  `controlOwner`, `controlEpoch` and `observationNeeded`.
- `POST /{session}/actions` accepts click, double_click, right_click, move, drag,
  scroll, type, key, press, hotkey, focus_window, select_display and wait. Host
  actions use ownership and return `200` with state; container actions retain
  their current token requirement and `204` response.
- `GET /{session}/screencast` upgrades to an authenticated WebSocket, also through
  the outbound tunnel. All viewers share a deduplicated JPEG capture loop.
  Commands are `control`, `display`, `mouse`, `key`, `paste`, `hotkey`, `ack`,
  `ping`, `pause`, `resume`. Acknowledge each frame to receive the next; state
  and safe gesture events continue independently of frame backpressure.
- `DELETE /{session}` closes capture and releases held input and the emergency
  hotkey, while leaving the user's applications running.

Control begins with the agent at epoch 1. Every ownership change cancels active
input, releases tracked keys/buttons and requires a fresh snapshot or screenshot
after handback. Live frames never clear this requirement. Display changes also
require observation. Coordinates refer to the returned image, with negative
physical monitor origins handled automatically. Physical user input transfers
control to manual. **Ctrl+Alt+Shift+Pause** immediately stops agent control;
**Ctrl+Alt+Shift+Backspace** is registered as a fallback if Pause is unavailable.
Disconnecting a manual viewer releases its held input without handing control
back to the agent.

Unicode typing supports up to 16 KiB including CJK and emoji without using the
clipboard. Ctrl+Alt+Delete, Ctrl+Alt+End, Win+L and shell Alt+F4 are blocked.
Errors `desktop_locked` and `uipi_blocked` return `409`, `hotkey_blocked` returns
`403`; these are nonfatal WebSocket errors. Elevated applications remain subject
to Windows privilege isolation. UI Automation semantic controls are deferred.

## Explicit trusted-node transport

Plain HTTP remains loopback-only. Direct private-node access requires all
three service options --tls-cert, --tls-key, --client-ca. The listener must
be a literal loopback or private IP, not a wildcard. The server verifies
client certificates and the existing bearer token. The client explicitly
selects a trusted server CA plus its client certificate and key using
client.NewRemote. HTTPS certificate name verification is retained. HTTP,
SSE and WebSocket use the same TLS trust.

Certificates, their distribution and rotation are operator-managed. There is
no automatic enrollment service, public daemon, reverse tunnel or device
discovery. Keep TLS keys outside the workload workspace and restrict access
to them. Reconnect to the same configured node and Operation ID to query
existing execution facts; GAM does not create a new execution on reconnect.

### Remote acceptance

Run `./scripts/verify-remote-node.sh` to exercise a disposable Linux node with
a private non-loopback listener and loopback-only host port publication.
The native host client verifies mTLS, file APIs, interactive PTY, Linux
execution facts, offset-based SSE reconnect, dedupe after service restart,
and cancellation. Temporary credentials and test resources are removed.
This cross-network fixture does not replace physical device acceptance.
For the latter, provision a second authorized device with its own GAM binary,
private test workspace and operation state, a certificate whose SAN matches
its configured endpoint, and the corresponding trusted client certificate.
Repeat the same behavior checks from the first device over the private link,
including restart of the second device's GAM service.

Use [the physical two-device procedure](REMOTE_ACCEPTANCE.md) and the opt-in
`scripts/verify-remote-acceptance.sh` entry for an operator-provisioned external
node. Its core, prepare-restart and verify-restart phases reuse the existing
Client and test helpers; all credentials, checkpoints and full logs stay in a
private directory outside the repository. The operator performs and confirms
only the dedicated test service restart. A local fixture checks this entry
without claiming physical device acceptance.

Physical Windows/WSL2 → macOS acceptance has passed all core A–F checks,
including operator-confirmed server restart and recovery of the original
Operation. See the [acceptance record](REMOTE_ACCEPTANCE_RECORD.md) for the
verified scope, environment, cleanup status and optional reverse direction.
