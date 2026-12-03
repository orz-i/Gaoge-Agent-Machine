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

Enable the native headless Chromium executable explicitly at service startup.
For example, add --browser-executable with its absolute executable path and
one or more --browser-origin flags specifying explicitly permitted HTTP(S)
navigation origins. A local workspace must be configured. Each session uses a
new temporary browser profile, not the user's everyday browser profile.
The direct-navigation allowlist is not a browser network sandbox: trusted
pages may still load subresources and redirect. No arbitrary CDP, debugging
endpoint, page JavaScript evaluation or browser profile attachment is exposed
by the service. Browser support in this increment is for the local backend.

Routes, relative to /v1:

- POST /machines/{id}/browsers: create a session.
- GET /machines/{id}/browsers/{session}/page: URL, title, visible text.
- POST /machines/{id}/browsers/{session}/actions: navigate, click, fill.
- GET /machines/{id}/browsers/{session}/screenshot: PNG.
- DELETE /machines/{id}/browsers/{session}: close.

## Desktop

Desktop support requires a dedicated GAM Linux guest with a private X display.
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
