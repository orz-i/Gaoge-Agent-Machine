# Computer capabilities

Browser and Desktop are ephemeral resources of a running Machine. The
existing Server/Client and Machine Core remain responsible for identity,
authorization and physical operations. Check `browser` for Chromium. For a
desktop, use [negotiated discovery](API.md#negotiated-desktops) even when
`Machine.desktop` is false. That flag describes legacy access. The server
admits one session per kind per Machine and up to eight sessions in total.
Sessions last at most 30 minutes and can be closed explicitly. Desktop
startup counts toward the deadline. Both desktop routes stop accepting input
at the whole second published in `expires_at`. Service shutdown, expiry and
container stop or removal trigger cleanup. The guest first requests a normal
graphical shutdown. Abrupt transport loss can leave scratch files until the
Machine is stopped. No operation is replayed to restore these sessions.
See [closing and failed creation](API.md#closing-and-failed-creation).

## Session controls and limits

All routes below are relative to `/v1`. For a writable negotiated desktop,
use [signed control](API.md#signed-control-and-recovery) and observe before
every input. The following table covers Browser and **legacy** desktops.

| Session | Control request | Go client | Input authorization |
|---|---|---|---|
| Local browser | `{"owner":"manual"}` | `BrowserControl` | Current owner and observation state |
| Windows/macOS host desktop | `{"owner":"manual"}` | `DesktopControl` | Current owner and observation state |
| Linux container desktop | `{"mode":"manual"}` | `TransferDesktopControl` | Current `control_token` on each action |

Both legacy desktop backends accept either field for compatibility. If `owner` and
`mode` are both nonempty, they must agree. The server and Go client enforce
the same 16 MiB limit on HTTP PNG bodies, defined by
[`v1.MaxScreenshotBytes`](../api/v1/desktop.go). The Linux guest worker also
limits its own PNG output to 8 MiB before it reaches the HTTP server.

Browser, Host Desktop and Guest Desktop share the [control lease and operation
gate](../machine/internal/control/lease.go). Each writable session has its own
lease. Browser and legacy Host also share the event subscription and screencast
model. Viewers share a capture source, with one latest-frame slot
per viewer. [The common WebSocket handler](../internal/server/computer_ws.go)
checks the session before a direct upgrade or tunnel `ws_ready`, sends initial
state, forwards gestures and state changes, and reads JSON commands. Both
streams carry base64 JPEG frames. Live frames never satisfy a required
observation after control returns to the agent.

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

### Browser routes

- POST /machines/{id}/browsers: create a session with an optional
  `{ "url": "http://localhost:3000", "width": 1280, "height": 800 }` body.
  Empty bodies are accepted. Returns `201` with the computer session fields
  plus `url`, `title`, `controlOwner`, `controlEpoch`, `observationNeeded`, and
  `viewport`. Width accepts 320–2560 and height accepts 240–1600.
- GET /machines/{id}/browsers: `{ "browsers": [...] }` with the same session fields.
- GET /machines/{id}/browsers/{session}/page: URL, title, visible text.
- GET /machines/{id}/browsers/{session}/snapshot: up to 150 visible interactive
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

### Text input and handback

For `fill` and `type`, [`v1.BrowserAction`](../api/v1/computer.go) uses
`Clear *bool` so an omitted `clear` differs from an explicit `false`.
Omit it to replace existing text with `fill` or append with `type`. Use
`"clear": true` to replace and `"clear": false` to append with either action.
For example, `{"kind":"fill","ref":"e1","text":".txt","clear":false}`
appends `.txt` to the referenced field.

Control starts with the agent at epoch 1. Each ownership change increments the
epoch, cancels active input, fences queued input, and requires a fresh observation.
Agent mutations while manual control is active return `409 manual_control`.
After handback, click/fill/type/press/scroll/hover/select and history mutations
return `409 observation_required` until a successful snapshot, screenshot, or
page read. Read-only observations remain available during manual control but
do not acknowledge handback. `PageInfo` and streamed frames never acknowledge
an observation. After handback, the agent may navigate or wait before observing.
Neither action clears `observationNeeded`.

### Browser screencast

`state` and `frame` messages include `controlEpoch`,
`observationNeeded`, and `viewport`. `gesture` messages carry the action lifecycle
(`target`, `dispatched`, `completed`/`failed`), target point/bounds, and safe hints;
labels never contain typed text or form values. Commands include `control`,
`mouse` (click count and modifiers), `key` (code, text, modifiers, press), `paste`
(up to 16 KiB, including composed CJK input), `navigate`, `history`, and `resize`.
`ack` is accepted without a response and JSON `ping` returns `pong`.
`input_rejected` errors have `fatal: false` and keep the socket open.

## Desktop

To work alongside a user, choose a dedicated running container and request
`managed` + `isolated`. On a host desktop, `displayId` selects a monitor.
All monitors in the session share the user's keyboard, pointer and focus.
Even a background action can cause the app to raise a window. If the task
needs both the user's existing window and isolated keyboard or pointer
input, stop. No current offer can satisfy both. See the [desktop isolation
study and design](DESKTOP_ISOLATION.md) and [v1 contract](API.md#negotiated-desktops).

### Desktop support and evidence

`gam version` still reports `0.4.0` on this source tree. The negotiated
extension postdates `a60289a` and has no release tag. Build the service,
SDK and guest from compatible sources. A version string, image label,
successful pairing or an old `desktop:true` cannot establish isolation.

| GAM host | Legacy desktop | Negotiated `local` | Negotiated Docker Linux guest |
|---|---|---|---|
| Windows | Opt-in interactive host and historical Docker Desktop Tk tests | UIA and native input adapters. Active unlocked nonzero WTS session, display identity and per-monitor DPI awareness required. | Requires the Linux engine. Current Windows service and physical-seat coexistence need dedicated runs. |
| Linux | Docker Tk. No host desktop. | No offers. An independent Linux service rejected `local` isolation over mTLS. | Same driver on a qualifying Engine. Linux arm64 guests and two virtual X11 seats exercised. Verify the native Docker service and physical seat separately. |
| macOS | Opt-in host on macOS 14+ and historical Docker Tk tests | Screen Recording for windows and capture, Accessibility and AX window identity for tree and targeted actions, Input Monitoring and takeover listener for shared input | Real macOS arm64 service and Docker Desktop Linux arm64 guest exercised with both editors. Physical host coexistence needs a dedicated run. |

On macOS, loss of the `_AXUIElementGetWindow` bridge prevents the driver
from proving AX window identity and removes negotiated tree and input
offers. Windows shared input requires UIA, physical activity detection and
a takeover hotkey. A visible frame alone never guarantees the active window
or control can receive input. Focus can change between the final OS check
and dispatch. Windows input timestamps can coincide. Keep `shared` for
tasks that can tolerate interference. A `targeted` app can activate itself.

Windows and macOS negotiated host checks include offline drivers, simulated
targets and failure tests. Cross-builds for `amd64` and `arm64` establish
build compatibility only. `local` never advertises `isolated`. WSLC has
legacy transport wiring but cannot attest device and redirection isolation.
It offers no negotiated private desktop. Native isolated Windows or macOS
apps, exclusive VM or remote login allocation, an unrestricted app launcher,
guest accessibility trees and negotiated WebSocket streaming are unavailable.
See [acceptance results](DESKTOP_ACCEPTANCE.md), [parallel X11 and IME tests](DESKTOP_PARALLEL_ACCEPTANCE.md)
and [remote desktop checks](DESKTOP_REMOTE.md) for the limits of each run.

### Desktop policy

Set `--desktop-policy-file FILE` on the **target** `gam serve`, `gam connect`,
`gam connect --daemon` or `gam daemon install`. Use a private regular file of
at most 1 MiB outside any workspace. Use Unix `0600` in a stable `0700`
directory or owner-only Windows ACLs. Keep daemon configuration outside the
workspace too. Replace the file atomically in that directory. Only the path
is stored in the daemon configuration.

- Omitting the option on first setup preserves legacy rules and offers no
  negotiated capabilities. Once a file is configured, every grant must be
  explicit. `legacyMachines` lists exact IDs including `local` for the **full**
  original protocol. Omit it for negotiated access only.
- Replace the document with `{"version":1}` to revoke **all** desktop grants.
  An empty, malformed, missing or unreadable configured file fails closed.
  Startup rejects an invalid file. A daemon reinstall normally retains the
  path. `gam daemon install --desktop-policy-file=` explicitly removes the
  path and **restores legacy rules**. Foreground `serve` and `connect` reject
  an empty path.
- For host observation only, enable `--allow-host-desktop` with a trusted
  local workspace and `{"version":1,"interactive":["read_only"]}`. Grant
  `targeted` and `shared` separately if needed. Every `local` desktop use, including
  legacy and remote observation, requires the flag. Managed apps use a
  separate `managed` grant per Machine, runtime, image ID, worker and app.
- Writable negotiated grants require `operatorPublicKey`, the padded standard
  base64 of the operator's 32 raw Ed25519 public key bytes. The service checks
  signatures for manual claim, reclaim and handback. The private key stays
  with the operator, outside GAM, Workbench, the agent and the guest. The
  service Bearer alone cannot authorize these transfers. The policy controls
  desktop access only. File, terminal and Operation access still use the
  service credentials. Use a dedicated Machine with trusted workloads.
- The target checks the admission grant and current file during the session.
  Expiry, removal, loss of a required capability or operator rotation on a
  writable session stops access. Extending a grant cannot extend an existing
  session past its original grant. Revocation also applies to running legacy
  sessions and streams. See [target authorization](../internal/desktopauth/README.md).

### Run a private desktop

This disposable loopback exercise uses a single trusted operator, a new
Machine and a ten-minute grant for the Tk editor. Use a Linux Docker Engine
with `runc`, memory, swap, CPU and PID limits, private IPC and cgroup
namespaces, `pidfd_open`, `pidfd_send_signal` and `PR_SET_PDEATHSIG`. Use
the same Engine and architecture for build and service. Keep the default
network `none`, GAM workspace volume and private `/tmp`. Host mounts, device
or display mapping, extra ports, modified system files and unsupported
images can prevent discovery. No host desktop flag is needed.

Run the commands from the repository root in two Unix shells with a private
temporary directory outside the workspace. They use Go, Docker CLI, OpenSSL,
curl, Python 3 and sed. The build script stages the
Linux `gam` binary for [Dockerfile.desktop](../Dockerfile.desktop). It uses
`node:24-bookworm-slim` and installs Xvfb, X11 tools, Tk, IDLE, Python Xlib
and CJK fonts. Allow package downloads or use a prebuilt matching image.
On Windows the equivalent image build is
`./scripts/build-desktop.ps1 -Tag gaoge-agent-machine:desktop-dev` with
Docker Desktop in Linux mode. See [Windows setup](../README.md#windows-quick-start-powershell).

**1. Start a target with no desktop grants.** In shell one, select the
running local Engine. Use its explicit socket if the Docker context points
elsewhere. Save the printed directory and leave `serve` in the foreground.
Use `GAM_DESKTOP_ARCH=amd64` or `GAM_DESKTOP_ARCH=arm64` for the build
script if the Engine architecture differs from the local Go default.

```sh
set -eu
umask 077
target=$(mktemp -d)
scope=desktop-$(openssl rand -hex 8)
tag=gam-desktop:$scope
DOCKER_HOST=$(docker context inspect --format '{{.Endpoints.docker.Host}}')
export DOCKER_HOST
sh scripts/build-desktop.sh "$tag"
docker image inspect --format '{{.Id}}' "$tag" > "$target/image"
printf '%s\n' "$tag" > "$target/tag"
CGO_ENABLED=0 go build -o "$target/gam" ./cmd/gam
openssl rand -hex 32 > "$target/token"
printf '%s\n' '{"version":1}' > "$target/desktop.json"
printf 'target=%s\n' "$target"
"$target/gam" serve --listen 127.0.0.1:0 --token-file "$target/token" \
  --docker-host "$DOCKER_HOST" --docker-scope "$scope" --image "$(cat "$target/image")" \
  --desktop-policy-file "$target/desktop.json" > "$target/url"
```

**2. Select the Machine.** In shell two, replace the `target` path with the
one printed in shell one. Wait for `url` to contain the listener address.
These commands allocate a scoped workspace, create a Machine from the
pinned image and start that exact ID.
For an existing deployment, use `GET /v1/machines` to select the intended
running Machine and inspect its full ID, workspace, backend and image.
Do not pick the first record or substitute `local`.

```sh
set -eu
umask 077
target=/replace/with/the/printed/path
base=$(cat "$target/url")
image=$(cat "$target/image")
printf 'Authorization: Bearer %s\n' "$(cat "$target/token")" > "$target/header"
desktop_api() {
  curl -qfsS --noproxy '*' --header "@$target/header" --header 'Content-Type: application/json' "$@"
}
desktop_create_id() {
  desktop_api --request POST "$@" | python3 -c 'import json, sys
print(json.load(sys.stdin)["id"])'
}
ws=$(desktop_create_id "$base/v1/workspaces")
body=$(printf '{"image":"%s","workspace":"%s"}' "$image" "$ws")
mid=$(desktop_create_id --data-binary "$body" "$base/v1/machines")
printf 'workspace=%s\nmachine=%s\n' "$ws" "$mid"
desktop_api "$base/v1/machines/$mid"
desktop_api --request POST "$base/v1/machines/$mid/start"
desktop_api "$base/v1/machines/$mid" > "$target/running.json"
desktop_api "$base/v1/machines/$mid/desktops?include=capabilities"
```

Expect `"capabilities":[]` at this point. On a lost creation response,
reconcile `GET /v1/machines` and `GET /v1/workspaces` in this scope before
proceeding. Save the scope printed in the temporary tag file after the
`gam-desktop:` prefix if you need to restart the service for cleanup.

**3. Build the operator example and authorize this test.** Continue in shell
two. The extraction command reads the complete [Go example](#go-operator-example)
from this document. Generate the seed in a separate private operator directory.
Pass only the public key into the target policy. In a real deployment,
install only observations and actions accepted together on the exact image,
worker version, app and Machine. This temporary grant is limited to this
disposable test. It supplies no acceptance evidence for other installations.
For a separate test of the restricted IDLE editor, set `app=org.python.idle`
in place of `app=gam.fixture.editor`. This changes both the grant and the
requested profile.

```sh
app=gam.fixture.editor
operator=$(mktemp -d)
sed -n '/^```go$/,/^```$/p' docs/COMPUTER.md | sed '/^```/d' > "$operator/main.go"
CGO_ENABLED=0 go build -o "$operator/example" "$operator/main.go"
openssl rand 32 > "$operator/seed"
pub=$("$operator/example" "$operator/seed")
python3 - "$target" "$mid" "$ws" "$image" "$pub" "$app" <<'PY'
import datetime, json, pathlib, sys
root, mid, ws, image, public, app = sys.argv[1:]
root = pathlib.Path(root)
machine = json.loads((root / 'running.json').read_text())
expected = dict(id=mid, workspace=ws, image=image, backend='container', state='running')
if any(machine.get(k) != v for k, v in expected.items()):
    raise SystemExit('unexpected Machine identity or state')
expires = datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(minutes=10)
grant = {
    'machineId': mid, 'runtime': 'docker', 'imageId': image, 'workerVersion': 'xvfb-1',
    'expiresAt': expires.isoformat(timespec='seconds'),
    'accepted': {'target': 'managed', 'inputPolicy': 'isolated', 'appId': app,
                 'observations': ['screenshot'], 'actions': [{'kind': 'type'}]},
}
tmp = root / 'desktop.new'
tmp.write_text(json.dumps({'version': 1, 'operatorPublicKey': public, 'managed': [grant]}))
tmp.replace(root / 'desktop.json')
PY
desktop_api "$base/v1/machines/$mid/desktops?include=capabilities"
"$operator/example" "$operator/seed" "$base" "$target/token" "$mid" "$app"
```

The expanded list should now offer one `managed` profile. Confirm the
printed IDs and type `manual` to take over and send the second test line.
Type `agent` at the next prompt to hand back. Expect verified text at epochs
1 and 2, then an 800×600 frame at epoch 3. The editor opens with its text
field focused. No click or other key is authorized. The example closes only
the session it verified.

If discovery is still empty, compare `running.json` with the policy. Check
the full ID, running state, exact `sha256:` image ID, `xvfb-1` label, app ID,
grant expiry and Engine settings. A tag or old image alone is insufficient.
When the service rejects a request, check the [error and delivery rules](API.md#delivery-and-transport-failures)
before deciding what to do next. Keep the same Machine and requested policy.

**4. Revoke and clean up.** Keep the listener running until cleanup finishes.
In shell two, check that the example closed successfully. After revocation,
expect an empty session list and empty offers. A policy change can hide a
session before its resources have been reclaimed.
Run the stop and removal commands only for the disposable resources created
above. If a result was uncertain, first inspect the actual state and reconcile
the IDs. Removing the Machine alone retains its workspace.

```sh
printf '%s\n' '{"version":1}' > "$target/desktop.new"
mv "$target/desktop.new" "$target/desktop.json"
desktop_api "$base/v1/machines/$mid/desktops?include=capabilities"
desktop_api --request POST "$base/v1/machines/$mid/stop"
desktop_api --request DELETE "$base/v1/machines/$mid"
desktop_api --request DELETE "$base/v1/workspaces/$ws"
rm "$operator/seed" "$operator/main.go" "$operator/example"
rmdir "$operator"
```

Stop `serve` with Ctrl+C in shell one. In that shell remove the temporary
image tag and private files after checking the service exit status.

```sh
docker image rm "$(cat "$target/tag")"
rm "$target/gam" "$target/image" "$target/tag" "$target/url" "$target/token" \
  "$target/header" "$target/running.json" "$target/desktop.json"
rmdir "$target"
```

### Go operator example

Run this on the operator's machine. With one argument it prints the public
key. With five it drives the disposable editor and prompts for each signature.
In an agent integration keep the signing step in a separate operator process
and pass the resulting signature to `Control`. Use the new token from each
verified receipt. `OpenStrictDesktop` does discovery and matching internally.

```go
package main

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
)

func main() {
	err := run()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	if len(os.Args) != 2 && len(os.Args) != 6 {
		return errors.New("expected SEED_FILE or SEED_FILE BASE_URL TOKEN_FILE MACHINE_ID APP_ID")
	}
	seed, err := os.ReadFile(os.Args[1])
	if err != nil || len(seed) != ed25519.SeedSize {
		return errors.New("expected a private 32-byte Ed25519 seed")
	}
	key := ed25519.NewKeyFromSeed(seed)
	if len(os.Args) == 2 {
		fmt.Println(base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey)))
		return nil
	}
	bearer, err := os.ReadFile(os.Args[3])
	if err != nil {
		return err
	}
	c, err := client.New(os.Args[2], strings.TrimSpace(string(bearer)))
	if err != nil {
		return err
	}
	defer c.Close()
	mid := os.Args[4]
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	err = edit(ctx, c, mid, os.Args[5], key)
	if errors.Is(err, client.ErrDesktopOutcomeUnknown) {
		fmt.Fprintln(os.Stderr, "Unknown effect. Inspect state before proceeding. No replay.")
		check, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		listing, readErr := c.DiscoverDesktops(check, mid)
		for _, s := range listing.Desktops {
			fmt.Printf("session %s owner %s epoch %d\n", s.ID, s.ControlOwner, s.ControlEpoch)
		}
		return errors.Join(err, readErr)
	}
	return err
}

func edit(ctx context.Context, c *client.Client, mid, app string, key ed25519.PrivateKey) (err error) {
	req := v1.DesktopStrictCreate{Width: 800, Height: 600, Require: v1.DesktopProfile{
		Target: "managed", InputPolicy: "isolated", AppID: app,
		Observations: []string{"screenshot"}, Actions: []v1.DesktopActionSpec{{Kind: "type"}},
	}}
	h, s, err := c.OpenStrictDesktop(ctx, mid, req)
	if err != nil {
		return err
	}
	defer func() {
		if errors.Is(err, client.ErrDesktopOutcomeUnknown) {
			return // Leave the evidence for inspection until revocation or expiry.
		}
		cleanup, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		err = errors.Join(err, h.Close(cleanup))
	}()
	token, epoch := s.Control.Token, s.ControlEpoch
	for _, next := range []string{"manual", "agent"} {
		frame, err := h.Screenshot(ctx, token)
		if err != nil {
			return err
		}
		text := fmt.Sprintf("GAM 测试 %d\n", epoch)
		result, err := h.Action(ctx, v1.DesktopStrictAction{
			Kind: "type", Text: &text, ControlToken: token,
			ExpectedEpoch: epoch, ObservationID: frame.ObservationID,
		})
		if err != nil {
			return err
		}
		fmt.Printf("epoch %d input %s\n", epoch, result.Delivery)
		if result.Delivery != v1.DesktopDeliveryVerified {
			return errors.New("input dispatched without readback, stopping")
		}
		fmt.Printf("Machine %s session %s epoch %d. Type %s to authorize transfer\n", mid, s.ID, epoch, next)
		var confirm string
		_, err = fmt.Scanln(&confirm)
		if err != nil || confirm != next {
			return errors.New("operator declined transfer")
		}
		sig, err := client.SignDesktopControl(key, mid, s.ID, next, epoch)
		if err != nil {
			return err
		}
		change := v1.DesktopStrictControl{Owner: next, ExpectedEpoch: epoch}
		if next == "agent" {
			change.ControlToken = token
		}
		grant, err := h.Control(ctx, change, sig)
		if err != nil {
			return err
		}
		token, epoch = grant.Token, grant.ControlEpoch
	}
	frame, err := h.Screenshot(ctx, token)
	if err != nil {
		return err
	}
	fmt.Printf("epoch %d frame %dx%d (%d PNG bytes)\n", epoch, frame.Width, frame.Height, len(frame.PNG))
	return nil
}
```

On an unknown effect the example reads the list once and stops. A live
session can remain until revocation or expiry. Inspect its state before
cleanup. A negotiated listing cannot restore a token. With an existing verified
handle, use `Refresh` and [signed manual reclaim](API.md#signed-control-and-recovery)
after a lost token, a detected manual interruption or physical takeover.
After a verified handback the agent must take a fresh observation. See
[integration coverage](../integration/desktop_strict_test.go) for exact
draft checks, denied writes and a lost response over the tunnel.

### Workbench and managed applications

In [Windows Workbench](../workbench/README.md#桌面会话) select a running
Machine and query desktop capabilities explicitly. Select a profile and,
for interactive desktops, a display. The UI manages only its own verified
sessions. It can show a single full frame, list windows, read a selected
tree, refresh, submit an external signature for transfer or reclaim and
close. Continuous preview polls HTTP one frame at a time for read-only
or manually held private sessions. Stop it and request a fresh single frame
before input. If stopping interrupts an in-flight manual observation, refresh
the session and sign a new manual claim before resuming. Hiding the view or
reaching expiry clears pending confirmations. After signed manual takeover
of an 800×600 private session, confirm a frame-pixel left click, submit
single-line text or choose an individual key as allowed by `bound`.
There is no automatic forwarding of
physical input or interactive-host action panel.

`gam.fixture.editor` uses Tk 8.6. `org.python.idle` uses the Python 3.11
IDLE `EditorWindow` with restricted plain-text draft handling. Each starts
in a fresh private Xvfb. Nonempty `type` inserts UTF-8 directly into the
checked widget and reads it back. It does not exercise a host IME. The
Save draft button checks the saved bytes. Other clicks and keys generally
return `unverified`. While the About dialog owns focus, text and clicks
outside it are rejected. Use an authorized Escape or the dialog's close
button. The draft is private scratch, removed on normal close. It is not a
workspace export. Stopping the disposable Machine clears residual `/tmp`
after an interrupted cleanup. No application, window, login or unsaved
document is copied from the host.

## Legacy desktop routes

The following sections document `POST /machines/{id}/desktops` and sessions
created through that route. For negotiated control, permissions and input
limits use the [v1 contract](API.md#negotiated-desktops) and [support matrix](#desktop-support-and-evidence).

### Linux container desktop

Container desktop support requires a dedicated GAM Linux guest with a private X display.
Build [Dockerfile.desktop](../Dockerfile.desktop) using `scripts/build-desktop.sh` (Unix) or
`scripts/build-desktop.ps1` (Windows Docker Desktop) and configure it in the
Machine Server's image allowlist. The shared container backend has historical
Docker coverage on macOS, Linux and Windows Docker Desktop. WSLC shares the
`StartDesktop` transport and still needs dedicated desktop-image validation.
The Machine record advertises legacy availability. Screenshots are bounded PNG
snapshots. Input is restricted to bounded pointer click, text and ordinary
key operations. The guest has its own display with no published VNC port.
The initial graphical application is a small Tk editor with a private
temporary draft. The ordinary GAM terminal remains separate.
General application launching and a full desktop window manager are deferred.

- `POST /machines/{id}/desktops` opens a 1280×800 desktop by default. Supply
  both `width` (320–1920) and `height` (200–1080) to override it. The response
  includes `control.mode` and `control.token`. The plain `GET` list can
  expose the current legacy guest token. Treat that list as sensitive.
- `GET /machines/{id}/desktops/{session}/screenshot` returns a full PNG.
- `POST /machines/{id}/desktops/{session}/control` takes `{"mode":"agent"}`
  or `{"mode":"manual"}` and returns a new `v1.DesktopControl` with `mode`
  and `token` in a `200` response. Even a transfer to the same mode rotates
  the token. No separate operator signature is required on this route.
- `POST /machines/{id}/desktops/{session}/actions` takes `click`, `type` or
  `key` with the latest `control_token`. Success returns an empty `204`
  without a delivery classification. A missing or stale token on a live
  session returns `403 denied`.
- `DELETE /machines/{id}/desktops/{session}` returns `204` on successful
  close. The legacy driver checks a matching worker success reply and normal
  PTY exit. A contradictory reply remains an error even after a clean exit.

Both modes use the same authenticated operator identity. On the current
server the common lease cancels queued input and stops long text between
UTF-8 batches of at most 256 bytes. A transfer revokes the previous token
before waiting for the worker. Stop, input release and the final Machine
check share a five-second deadline. Failure to confirm them freezes input
and retires the session without a new token.

If a manual action is interrupted in flight or the server detects failure
to deliver a manual grant or action response, it revokes that generation.
After release the mode stays `manual` with an empty token. An authorized
caller can explicitly request `manual` again or transfer to `agent`.
Ordinary HTTP completion and idle disconnects leave control in place.
Late failures cannot revoke a newer token. Interrupted input may have
written a prefix. Never replay an uncertain action. Container desktops
support HTTP screenshots only. They have no live screencast or accessibility tree.

### Windows and macOS host desktop

`gam serve --allow-host-desktop` and `gam connect --allow-host-desktop` enable
preview and control of the current interactive Windows or macOS host desktop.
The flag defaults to false and persists with `gam daemon install` or
`gam connect --daemon`. Noninteractive sessions and locked or secure desktops
are unavailable. Linux keeps host desktop support disabled. Both supported host
implementations are pure Go and build with `CGO_ENABLED=0`.

The macOS driver requires **macOS 14 or later**. It calls ScreenCaptureKit,
Quartz and Accessibility through `purego`. In **System Settings → Privacy &
Security**, grant access to the app macOS identifies as running GAM. A terminal
and a per-user LaunchAgent may have different permissions.

| macOS feature | Required permissions |
|---|---|
| Window list, screenshots and live preview | Screen & System Audio Recording (Screen Recording on some versions) |
| Read the AX control tree | Screen Recording and Accessibility |
| Control windows, controls, keyboard and pointer | Screen Recording, Accessibility and Input Monitoring |

Use a stable path for the `gam` binary and restart the service after changing
permissions. GAM checks access without requesting it. On macOS, `desktop` on
`GET /v1/machines/local` indicates preview availability under the legacy grant.

- Screen Recording alone allows preview and ordinary snapshots, which include
  the visible window list. Without it, opening an opted-in session, taking a
  snapshot or capturing a screenshot returns `403 screen_recording_permission_required`.
- Without Accessibility, an ordinary snapshot reports `accessibility.supported`
  as `false` and an AX tree query returns `501 accessibility_unavailable`.
  With Accessibility, tree queries work even without Input Monitoring.
- AX writes, `focus_window`, keyboard and pointer input require all three
  permissions and an active takeover listener. With preview available, missing
  control permissions or an inactive listener cause `403 accessibility_permission_required`.

To run locally from a macOS checkout, build once and start the authenticated
loopback service in the logged-in user's session. Use a trusted workspace.

```sh
CGO_ENABLED=0 go build -o ./gam ./cmd/gam
mkdir -p "$HOME/gam-workspace"
./gam connect --local-only --workspace "$HOME/gam-workspace" --allow-host-desktop
```

The default macOS state directory is `~/Library/Application Support/gam`.
Read `local_api.address` from `management.json` and use the private
`local-management-token` file for bearer authentication. See
[local service discovery](API.md#outbound-reverse-tunnel-gam-connect).
An existing `gam serve` deployment can add `--allow-host-desktop` to its
usual arguments.

On Windows, the service must run in the user's interactive session. Session 0
is unavailable and elevated windows remain subject to privilege isolation.

These routes use the `/v1/machines/local/desktops` prefix.

- `POST` with `{"width":1280,"height":800}` opens the primary display. Supply
  a `displayId` from `displays` to target a specific monitor. Image bounds
  preserve aspect ratio without changing monitor settings. `GET` lists live
  sessions as `{ "desktops": [...] }`.
- `GET /{session}/snapshot` returns displays, active window and up to 40 visible
  windows with bounds, PID and process name. `GET /{session}/screenshot` returns
  PNG and `X-Desktop-Width`, `X-Desktop-Height`, `X-Desktop-Display-Id` headers.
  `displayId` can target another monitor without changing the input display.
  Optional `maxWidth` and `maxHeight` bound the image. `region=x,y,w,h` crops
  a positive rectangle within 0–1000 on each axis. `DesktopScreenshotWithOptions`
  reads the PNG and metadata, including the display dimensions, scale factor
  and region when present.
- `POST /{session}/control` accepts `{ "owner": "manual" }` or
  `{ "owner": "agent" }`. Read `controlOwner`, `controlEpoch` and
  `observationNeeded` from `v1.DesktopControlResult`. The response also
  carries `mode` and `token` for compatibility.
- `POST /{session}/actions` accepts click, double_click, right_click, move, drag,
  scroll, type, key, press, hotkey, focus_window, select_display and wait. Host
  actions use ownership and return `200` with state and the dispatch `method`.
  Element actions are described below.
- `GET /{session}/screencast` upgrades to an authenticated WebSocket, also through
  the outbound tunnel. All viewers share a deduplicated JPEG capture loop.
  Commands are `control`, `display`, `mouse`, `key`, `paste`, `hotkey`, `ack`,
  `ping`, `pause`, `resume` and `viewport`. Send `viewport` with `quality`,
  `maxWidth` or `maxHeight` to update viewer preferences. Acknowledge each
  frame with `ack` to receive the next. State
  and safe gesture events continue independently of frame backpressure.
- `DELETE /{session}` stops capture and takeover monitoring, releases held
  input and leaves the user's applications running.

Control begins with the agent at epoch 1. Every ownership change increments
the epoch, cancels active input and releases tracked keys and buttons. If the
selected monitor disappears, this legacy host route selects the first available
display. A negotiated session stops on a changed mapping. A lock
or loss of Screen Recording invalidates buffered frames and element refs.
Loss of the macOS takeover listener can transfer control to `manual`.

After unlocking or restoring Screen Recording, the session keeps reporting the
lock or recording error until a snapshot, screenshot or live frame succeeds.
Preview can resume while `observationNeeded` is still true.

To resume agent input after recovery, a display change or manual takeover,
check `controlOwner`. While it is `manual`, agent actions return
`409 manual_control`. Once control returns to `agent`, take a fresh snapshot
or an uncropped screenshot of the selected display. A live frame, a crop or a
screenshot of another monitor leaves the agent's observation requirement in
place (`409 observation_required`).

HTTP pointer actions accept `coordSpace` values `frame` (default, session image
pixels), `normalized` (0–1), `normalized_1000` (0–1000) and `screen` (global
desktop coordinates, including negative monitor origins). `screen` uses
physical pixels on Windows and Quartz points on macOS. On a Retina display,
use the returned frame dimensions for `frame` input. GAM handles the backing
scale. WebSocket mouse commands accept `frame` and `normalized`. Use
`normalized` when the stream resolution differs from the session image.

Physical user input during agent control can transfer ownership to manual.
Disconnecting a manual viewer releases its held input without handing control
back to the agent. Unicode typing supports up to 16 KiB including CJK and
emoji without using the clipboard.

- **macOS** — Press **Control + Option + Shift + ⌫** (Backspace) locally to
  take control even while the agent is idle. A read-only Quartz listener
  detects keyboard and pointer activity during an action and for 1.5 seconds
  afterwards. It does not consume the shortcut. GAM blocks injection of the
  takeover chord, Control+Command+Q, Command+Shift+Q (including Option),
  Command+Option+Escape, Control+Option+Forward Delete and Control+Option+End.
- **Windows** — Press **Ctrl+Alt+Shift+Pause** to stop agent control.
  **Ctrl+Alt+Shift+Backspace** is registered as a fallback if Pause is unavailable.
  Ctrl+Alt+Delete, Ctrl+Alt+End, Win+L and shell Alt+F4 are blocked.

`desktop_locked` and Windows `uipi_blocked` return `409`. `hotkey_blocked`
returns `403`. These errors and the two macOS permission errors are nonfatal
on the WebSocket.

### Windows UI Automation and macOS Accessibility

`GET /{session}/snapshot?includeTree=true` requests elements for one window.
Choose a window with `windowId` or `windowTitle` and filter by `role`,
`name` or `automationId`. `maxDepth` defaults to 6 and allows up to 12.
`maxElements` defaults to 120 and allows up to 300. Check `accessibility`,
`elements` and `elementsTruncated`. Password values are omitted. Use refs from
the latest element query, since a new query replaces the reference map.

Send an element's `ref` and a supported `kind` to `POST /{session}/actions`,
for example `{"kind":"invoke","ref":"e1","mode":"accessibility"}`.
Other semantic actions include `set_value`, `toggle`, `select`, `expand`,
`collapse` and `focus`. Here `mode` selects how to dispatch the action.
`auto` (the default) tries the platform accessibility engine for a ref.
Windows uses UI Automation (`uia`) and can fall back to background window
messages. Use `mode: "background"` only when `accessibility.backgroundDispatch`
is `true`. macOS uses AXUIElement (`ax`) and omits this field from JSON because
it is false. Explicit background dispatch returns `409 action_unsupported` on
macOS. An AX action on a window behind another app may activate the target app.

Use each element's `actions` list to see what the application exposes. `auto`
never sends physical input as a fallback for a ref. To click an element's
center with the pointer, send `{"kind":"click","mode":"input","ref":"e1"}`.
A control transfer, display change, frame resize or loss of AX access invalidates
element references. After restoring AX access or receiving `409 element_stale`,
query the tree again and use the new refs. Use the opaque window IDs from the
latest snapshot with `focus_window`.

To exercise macOS control in a temporary editor document, select the editor's
window in a snapshot. Send `{"kind":"focus_window","windowId":"<id>"}` to
`POST /{session}/actions` and verify the target is active. With the insertion
point in the empty document, send `{"kind":"type","text":"GAM 中文 😀"}`.
Check the text in a fresh screenshot, then query the same window with
`includeTree=true&windowId=<id>&role=textbox`. For a writable field, use its
latest ref with `{"kind":"set_value","ref":"<ref>","text":"AX","mode":"accessibility"}`
and verify the changed value in a new tree. Apps that draw their own controls
may expose a limited tree.

## Explicit trusted-node transport

For negotiated remote desktops use the [remote desktop procedure](DESKTOP_REMOTE.md).
Choose the Machine on the target and install the policy there. Remote
`local` still refers to that node's interactive desktop. Neither mTLS nor
the reverse tunnel grants exclusive use of a login session.

Plain HTTP remains loopback-only. Direct private-node access requires all
three service options --tls-cert, --tls-key, --client-ca. The listener must
be a literal loopback or private IP, not a wildcard. The server verifies
client certificates and the existing bearer token. The client explicitly
selects a trusted server CA plus its client certificate and key using
client.NewRemote. HTTPS certificate name verification is retained. HTTP,
SSE and WebSocket use the same TLS trust.

The operator manages certificates, distribution and rotation. For outbound
pairing and local Workbench discovery, see [`gam connect`](API.md#outbound-reverse-tunnel-gam-connect).
Keep TLS keys outside the workload workspace and restrict access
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

Use [the archived physical two-device procedure](archive/REMOTE_ACCEPTANCE.md) and the opt-in
`scripts/verify-remote-acceptance.sh` entry for an operator-provisioned external
node. Its core, prepare-restart and verify-restart phases reuse the existing
Client and test helpers; all credentials, checkpoints and full logs stay in a
private directory outside the repository. The operator performs and confirms
only the dedicated test service restart. A local fixture checks this entry
without claiming physical device acceptance.

Physical Windows/WSL2 → macOS acceptance has passed all core A–F checks,
including operator-confirmed server restart and recovery of the original
Operation. See the [acceptance record](archive/REMOTE_ACCEPTANCE_RECORD.md) for the
verified scope, environment, cleanup status and optional reverse direction.
