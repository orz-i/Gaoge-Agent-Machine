# Android Mobile Support (Phase 1 – Phase 3)

Android devices are exposed as GAM-managed compute targets (`backend: "android"`,
`os: "android"`) either through a host running `gam serve` or `gam connect` over
ADB, or directly from the standalone on-device Android app
([`tools/android-app/`](../tools/android-app/)) over an outbound reverse tunnel
(`transport: "on_device"`). GAM does not port `workbench` to Android, and iOS is
out of scope.

Mobile sessions are **strict-only** and **HTTP-only** (no legacy fallback route
and no WebSocket screencast). They reuse the same `Content-Digest` validation,
one-shot `observationId` consumption, `machine/internal/control.Lease`
semantics, and `verified` / `unverified` / `not_delivered` / `outcome_unknown`
delivery reporting as negotiated desktops (see [API.md](API.md) and
[COMPUTER.md](COMPUTER.md)).

## Scope (Phase 1 – Phase 3)

- **Topology**:
  - Host-managed Android over ADB (`usb`, `tls_mdns`, `emulator`, and opt-in
    `tcp`), plus lightweight CLI helpers (`gam android devices`,
    `gam android pair`, and `gam android avd list|start|stop`).
  - Standalone on-device Android app (`transport: "on_device"`,
    `workerVersion: "android-app-1"`, `tools/android-app/`) embedding the Go
    node (`internal/androidnode/` + `cmd/gam-android-node/` `libgamnode.so` via
    NDK `-buildmode=c-shared`, zero `golang.org/x/mobile` dependency) and
    reusing `internal/tunnel`, `internal/server` (via exported
    `server.AndroidBackend` / `Config.AndroidBackend`), `internal/mobileauth`,
    and `machine/android.StartConnectedSession`.
  - Redroid (Docker `--privileged`) and Cuttlefish remain deferred.
- **Session surface**:
  - `target: "interactive"` (primary display `0`) with `inputPolicy` in
    `read_only`, `targeted`, or `shared`.
  - `target: "managed"` with `inputPolicy: "shared"` for best-effort Android
    `VirtualDisplay` sessions (requires `--allow-android-virtual-display` and
    per-grant `"allowVirtualDisplay": true`; `MobileSession.sharedChannels` must
    be explicitly populated with `["audio", "clipboard", "notifications"]`).
  - `target: "managed"` with `inputPolicy: "isolated"` strictly reserved for
    operator-attested exclusive devices/VMs (requires per-grant
    `"exclusive": true`; `sharedChannels` must remain empty).
- **Privilege execution**:
  - `adb_shell` (`UID 2000`): supported under `--allow-android` + policy.
  - `root` (`UID 0`): supported in Phase 2 when **both** `--allow-android-root`
    and a policy grant permit it, **and** live `ProbeRoot` (`id -u`,
    `su 0 id -u`, or `su -c 'id -u'`) confirms `uid=0`. Adds `stop_app`,
    `pm_clear`, and `settings_put` (exact `namespace` pinned to `system`,
    `secure`, or `global`). `uinput_tap` and `uinput_swipe` are **not**
    advertised in `Discover` and explicitly return `action_unsupported` (never
    silently falling back to `injectInputEvent`).
  - `ProbeRoot` is never invoked for `adb_shell`-only discovery or sessions. If
    root is unavailable on a device, `Discover` omits `root` profiles without
    failing `adb_shell`, and requesting `root` fails with `capability_unavailable`.
  - `app_sandbox`, `device_owner`, and `system_privileged` remain policy/protocol
    skeletons only and are rejected by `StartStrictSession`.
- **Opt-in Android sandbox (Files, Terminal, Durable Operations)**:
  - Disabled by default (`terminal`, `browser`, and `desktop` are `false`;
    `/files*` and `/operations*` return `409 disabled`).
  - Enabled per device when `--allow-android-sandbox` is passed, the static
    Linux guest binary (`gam-linux-arm64` or `gam-linux-amd64`) is available in
    `--android-guest-dir` (or `GAM_ANDROID_GUEST_DIR` / next to `gam`), and an
    active policy grant pins its exact `guestSha256` alongside `allowFiles`,
    `allowTerminal`, and/or `allowOperations`.
  - Reuses the standard guest file/coding/operation/terminal protocol via
    `/data/local/tmp/gam-guest-<sha[:16]>` (mode `0500`, `sha256sum`-verified),
    workspace `/data/local/tmp/gam-workspace` (`0700`), and operation state dir
    `/data/local/tmp/gam-state` (`0700`) over `adb shell -T` with POSIX
    single-quoted `argv` (rejecting NUL bytes). Operations pass the device
    `boot_id` via `--generation` instead of `--guest-generation`, and terminals
    invoke `terminal-worker --workspace /data/local/tmp/gam-workspace`.
  - `Machine.terminal` is `true` only when the matching `guestSha256` and
    `allowTerminal: true` are active; `AuthorizeSandbox` re-reads the policy
    file so revocations take effect immediately.
  - `browser` and `desktop` remain `false` (`409 disabled`); physical lifecycle
    mutations (`start`, `stop`, `remove`) return `403 denied`; legacy
    `POST /mobiles` returns `405`.
- **Workbench & downstream status**: The desktop MyGo Workbench
  ([`workbench/`](../workbench/README.md#移动端会话)) surfaces Android machines
  with an `Android` badge, enables Files/Tasks when `terminal: true` (while
  keeping container lifecycle actions disabled), and provides a dedicated
  `移动端` view for strict mobile discovery, negotiation, preview, and
  confirmation-gated actions. Downstream `Gaoge` integration (`backend`,
  `agent-server`, and `frontend`) is now implemented (note `Gaoge/desktop` only
  runs `gam connect --local-only` and remains unchanged, and
  `Gaoge-Agent-Runtime` requires zero changes because it is tool-agnostic and
  already allowlists `agent.transport_paused`); live end-to-end runs against a
  full `Gaoge` + PostgreSQL stack and a physical Android device remain
  unverified.

## Privilege tiers

The wire protocol and policy file use an explicit `privilegeTier` enum instead
of a `privileged` boolean
([`api/v1/mobile_strict.go`](../api/v1/mobile_strict.go)). Profile matching is
exact: a request never silently upgrades or downgrades across tiers.

| Tier | Intent | Runtime gate | Execution status |
|---|---|---|---|
| `app_sandbox` | On-device unprivileged app (`android-app-1`) | Policy only (`on_device`) | **Implemented** (standalone APK `L0`; unverified live on device) |
| `adb_shell` | Host ADB shell (`UID 2000`) | `--allow-android` + policy | **Supported** |
| `device_owner` | Managed Device Owner | `--allow-android-device-owner` + policy | Policy skeleton only (rejected at start) |
| `root` | Privileged `UID 0` (`stop_app`, `pm_clear`, `settings_put`) | `--allow-android-root` + policy + live `uid=0` probe | **Implemented** (`uinput_*` explicitly `action_unsupported`; unverified on a live rooted device) |
| `system_privileged` | Priv-app / system partition | Denied (no CLI flag) | Policy skeleton only |

## Profile split (`read_only`, `targeted`, `shared`)

Matching [`api/v1/mobile_profile.go`](../api/v1/mobile_profile.go), `mode: "accessibility"`
actions (`invoke`, `set_value`) are valid only under `targeted`, matching the
desktop strict contract:

- `read_only`: `observations` (`screenshot`, `windows`, `tree`), empty non-null
  `actions: []`, no write lease or control token.
- `targeted`: requires `allowedPackages`; offers `invoke` and `set_value`
  (`mode: "accessibility"`).
- `shared`: requires `allowedPackages`; offers `tap`, `long_press`, `swipe`
  (`coordSpace: "frame"`), `type` (`accessibility_set_text`, `key_events_ascii`),
  explicit allowlisted single `key` names, and `launch_app`. Does not include
  `invoke` or `set_value`.

## Security boundaries

- **Fail-closed policy**: `--allow-android` requires an explicit
  `--mobile-policy-file` outside the workspace with private filesystem
  permissions (reusing `desktopauth.OpenPrivateFile`). Omitting or supplying an
  empty policy file denies all Android discovery and session creation.
- **Target pinning**: Every policy grant pins `machineId`
  (`android-<sha256("gam.android.v1\n" + stableSerial)>`), `buildFingerprint`,
  `workerVersion` (`android-agent-2`), `workerSha256`, `transport`, `expiresAt`,
  and the exact accepted `MobileProfile`. Writable grants (`targeted`, `shared`,
  `isolated`) additionally require `operatorPublicKey` and non-empty
  `allowedPackages`. Sandbox grants (`allowFiles`, `allowTerminal`,
  `allowOperations`) additionally require `guestSha256`. Instance fingerprints
  are tracked per `privilegeTier` (`uid=0` vs `uid=2000`).
- **Insecure TCP opt-in**: Plaintext ADB TCP (`host:port`) devices are hidden
  and rejected unless **both** `--allow-android-insecure-tcp` and per-device
  `"allowInsecureTcp": true` are set.
- **No bypasses**: GAM does not bypass `FLAG_SECURE`, does not hide root/ADB,
  and does not auto-unlock devices. Locked devices return `409 mobile_locked`;
  visible `FLAG_SECURE` windows (or unreadable `dumpsys window windows`) fail
  closed on screenshot with `409 secure_window_blocked`; geometry/rotation drift
  invalidates the active observation with `409 orientation_changed`.
- **Password redaction**: Both `TreeInspector.java` and
  [`machine/android/protocol.go`](../machine/android/protocol.go) clear `name`,
  `value`, and `contentDesc` when `password` is `true`.
- **On-device agent hardening**: `gam-android-agent.jar` is copied to
  `/data/local/tmp/gam-agent-<digest[:16]>.jar`, locked to mode `0400`, and
  verified with `sha256sum` before launch (and re-hashed locally against the
  pinned discovery digest). The process checks `Process.myUid() == 2000` in
  `--mode=shell`, binds a random abstract socket `gam-agent-<32hex>`, checks
  `SO_PEERCRED` (`UID 2000` or `0`), reads a 64-hex per-session auth token from
  `stdin` (never argv/env), compares it with `MessageDigest.isEqual` on the
  first `hello` frame, and closes the `LocalServerSocket` immediately after the
  single authorized client connects.
- **Domain-separated control transfer**: Manual/agent control transfers require
  an Ed25519 signature in `X-Mobile-Control-Authorization` using domain
  `gam.mobile.control.v1` ([`internal/mobileauth`](../internal/mobileauth/policy.go)),
  distinct from desktop control signatures. Unexpected `X-Desktop-*`,
  `X-Mobile-*`, or `Content-Digest` headers are rejected.

## Build the Android agent DEX JAR

The agent source lives in [`tools/android-agent/`](../tools/android-agent/) with
zero third-party dependencies. It is compiled with `javac` (JDK 17+) and
Android SDK `d8` (`--min-api 29`) and is **not** committed to Git. Default
output: `.cache/android-agent/gam-android-agent.jar`.

PowerShell (Windows):

```powershell
pwsh -NoProfile -File .\scripts\build-android-agent.ps1
```

Bash (Linux / macOS):

```sh
./scripts/build-android-agent.sh
```

Both scripts auto-detect `ANDROID_HOME` / `ANDROID_SDK_ROOT` (and standard SDK
install paths) and print the output path, size, and `sha256:` digest to pin in
`mobile-policy.json`.

## Build the standalone on-device Android app (APK)

The standalone app (`com.gaoge.gam.node`, `minSdk 29`, `targetSdk 35`,
`workerVersion: "android-app-1"`) lives in [`tools/android-app/`](../tools/android-app/)
with zero Gradle/Maven dependencies. It embeds the Go node
([`internal/androidnode/`](../internal/androidnode/) +
[`cmd/gam-android-node/`](../cmd/gam-android-node/)) as `libgamnode.so`
(compiled with NDK `c-shared` and `-Wl,-z,max-page-size=16384`), directly
compiles the shared public `Framing.java` from `tools/android-agent/`, and packs
`classes.dex` and `lib/<abi>/libgamnode.so` uncompressed with 16 KB `zipalign`
(`-P 16 -f 4`) and `apksigner`.

- **UI layout**: Keeps everyday flows focused across three bottom-navigation
  tabs (`首页`, `权限`, `设置`) with a dedicated pairing sub-page (`连接服务端`)
  and an opt-in `高级与开发者` sub-page for raw device fingerprints,
  `mobile-policy.json` editing, and on-demand `su` / `Shizuku` / `Device Owner`
  probing. The default access mode is deny-all (`全部禁止`); a single tap
  switches to `仅查看` using the native pinned read-only policy template.
- **Execution & security boundary**: Executes `L0` (`app_sandbox`) only via
  `GamAccessibilityService` (does **not** set `isAccessibilityTool="true"`;
  API 30+ `takeScreenshot` maps `ERROR_TAKE_SCREENSHOT_SECURE_WINDOW` to
  `secure_window_blocked`; optional single-use `MediaProjection` for API 29 or
  opt-in without persisting consent `Intent`). Communicates with `libgamnode.so`
  over a private filesystem Unix socket `<filesDir>/gam/b.sock` (`0600`) gated
  by `SO_PEERCRED` (`uid == Process.myUid()`) and a 64-hex per-start
  `authToken` verified with `MessageDigest.isEqual`. Does **not** advertise or
  execute `root`, `Shizuku`, or `device_owner` in the standalone APK; `su` is
  probed only when the operator explicitly taps the probe button.
- **Sideload & Android 13+/17+ notice**: Sideloaded installs on Android 13+ must
  allow Restricted Settings in App Info before enabling the Accessibility
  Service. Android 17+ Advanced Protection may restrict accessibility control
  for non-store apps.

PowerShell (Windows):

```powershell
pwsh -NoProfile -File .\scripts\build-android-app.ps1
```

POSIX shell (Linux / macOS):

```sh
./scripts/build-android-app.sh
```

Default output: `.cache/android-app/gam-android-node.apk` (not committed to
Git; signed with an ephemeral `.cache/android-app/debug.keystore` unless
`-Keystore` / `KEYSTORE` and `-KeystorePassEnv` / `KEYSTORE_PASS_ENV` are set).

## Configure and run

Create a private policy file outside any workspace (mode `0600` on POSIX;
owner/SYSTEM/Administrators ACL only on Windows). Minimal read-only example:

```json
{
  "version": 1,
  "devices": [
    {
      "machineId": "android-<64-hex>",
      "buildFingerprint": "google/sdk_gphone64_x86_64/emu64xa:16/BP41.250916.009.A1/14246511:user/release-keys",
      "workerVersion": "android-agent-2",
      "workerSha256": "sha256:<64-hex>",
      "transport": "emulator",
      "expiresAt": "2030-01-01T00:00:00Z",
      "accepted": {
        "target": "interactive",
        "inputPolicy": "read_only",
        "privilegeTier": "adb_shell",
        "observations": ["screenshot", "windows", "tree"],
        "actions": []
      }
    }
  ]
}
```

Start `gam serve` (or pass the same flags to `gam connect`):

```powershell
gam serve --listen 127.0.0.1:8789 `
  --token-file C:\private\gam-token `
  --allow-android `
  --mobile-policy-file C:\private\mobile-policy.json `
  --android-agent-jar .\.cache\android-agent\gam-android-agent.jar
```

If `--android-agent-jar` is omitted, GAM checks `GAM_ANDROID_AGENT_JAR` and then
`gam-android-agent.jar` next to the `gam` binary.

Optional Phase 2 flags (all require `--allow-android` and `--mobile-policy-file`,
and are also supported by `gam connect` and persisted by `gam daemon install`):

- `--allow-android-root`: allow `privilegeTier=root` discovery/execution when
  granted by policy and confirmed `uid=0` on the device.
- `--allow-android-virtual-display`: allow `managed` + `shared` `VirtualDisplay`
  sessions when granted by policy (`"allowVirtualDisplay": true`).
- `--allow-android-sandbox`: enable opt-in Files, Terminal, and Durable
  Operations via the pinned static Linux `gam` guest binary.
- `--android-guest-dir DIR`: directory holding `gam-linux-arm64` /
  `gam-linux-amd64` (defaults to `GAM_ANDROID_GUEST_DIR`, then next to `gam`).
- `--emulator-executable PATH`: optional explicit Android `emulator` binary path.

### CLI helpers

```powershell
# Print pinned machineId, buildFingerprint, workerSha256, and guestSha256
gam android devices --android-agent-jar .\.cache\android-agent\gam-android-agent.jar `
  --android-guest-dir .\.cache\quality\reports\build --json

# Wireless TLS pairing (reads pairing code from stdin; never argv)
"123456" | gam android pair --addr 192.168.1.50:37123

# Lightweight AVD helpers (no disk mutations)
gam android avd list --json
gam android avd start --name Medium_Phone_API_36.1 --no-snapshot-save
gam android avd stop --serial emulator-5554
```

### HTTP routes

All routes live under `/v1/machines/{machine}`:

- `GET /mobiles` (redacted active sessions) and `GET /mobiles?include=capabilities`
  (sessions, filtered `capabilities`, `displays`, `device`)
- `POST /mobiles/strict` (requires `Content-Digest` matching raw JSON bytes)
- `GET /mobiles/{session}/screenshot` (PNG body + `X-Mobile-Observation-Id`,
  `X-Mobile-Display-Id`, `X-Mobile-Width`, `X-Mobile-Height`,
  `X-Mobile-Rotation`, optional `X-Mobile-DPI` / `X-Mobile-Scale-Factor`)
- `GET /mobiles/{session}/snapshot` (windows list; optional `includeTree=true`,
  `windowId`, `role`, `name`, `automationId`, `maxDepth`, `maxElements`)
- `POST /mobiles/{session}/actions` (writable sessions; requires `control_token`,
  `expectedEpoch`, and one-shot `observationId`)
- `POST /mobiles/{session}/control` (writable sessions; requires
  `X-Mobile-Control-Authorization`)
- `DELETE /mobiles/{session}` (closes session and removes ADB port forward)

Writable observation requests pass the lease token in `X-Mobile-Control-Token`.

## Verification record

### Phase 2 & Phase 3 physical device verification (2026-12-18, OnePlus 8T, non-root)

- **Host**: Windows 11 (build `26200`, `amd64`), USB ADB (`adb.exe` 37.0.1).
- **Device**: OnePlus 8T (`KB2000`, `...a6a3`), Android 14 (SDK 34, ColorOS 14,
  `arm64-v8a`, security patch `2024-08-05`,
  `OnePlus/OnePlus8T_CH/OnePlus8T:14/UKQ1.230924.001/R.1983865_1_2:user/release-keys`),
  `1080x2400`, `480 dpi`, `uid=2000(shell)`, non-root.
- **Artifacts verified**:
  - `.cache/android-agent/gam-android-agent.jar` (`android-agent-2`, 39,355 B,
    `sha256:daef648a05a4fdf86f8156669ea69a0bfe8de4e2235c5f4c9d1fe8b759910f7a`).
  - `.cache/quality/reports/build/gam-linux-arm64` (18,731,984 B,
    `sha256:4c522ffebb892d34a280fc6484861633b8725febd3da9c242c992d18bf128037`).
  - `.cache/android-app/gam-android-node.apk` (`android-app-1`, 28,245,027 B,
    `sha256:54e3d0c976881d144b4c5004b49b4f7e7a8206d6c03057fc64aa984b5e1d837f`;
    `zipalign -c -P 16 4` PASS, `apksigner verify` PASS).
- **Phase 2 USB `gam serve` E2E (`10/10` PASS, empty `gam serve` stderr, zero
  leaked forwards or stray `app_process`/`gam-guest` processes)**:
  - `GET /v1/machines` (319 ms): `backend=android`, `state=running`,
    `arch=arm64`, `terminal=true`, `browser=false`, `desktop=false`.
  - `DiscoverMobiles` (1.248 s): 3 `adb_shell` offers
    (`interactive/read_only`, `interactive/shared`, `managed/shared`); `root`
    omitted on non-root even with `--allow-android-root`.
  - `POST /mobiles/strict` `root` -> `409 capability_unavailable` (1.212 s).
  - Sandbox Files (4.997 s): `Upload` / `List` / `Download` / `Remove`
    round-tripped a 46-byte binary payload containing `\r\n\x00\xff\n` bit-for-bit.
  - Sandbox Operation (2.93 s): `Submit` / `Query` / `ReadOutput`
    (`state=succeeded`, `exit=0`, `stdout="gam-op-ok\naarch64\n2000"`).
  - Sandbox Terminal (1.526 s): PTY `exit=0`, 109 bytes output, clean close.
  - Interactive `read_only` (8.036 s): `android-agent-2` screenshot
    (150,354 B, `1080x2400`, `rot=0`), 2 windows, `Refresh` matched, closed.
  - Interactive `shared` (6.963 s): `SignMobileControl` `manual` (epoch 2) ->
    `Refresh` -> `agent` (epoch 3), closed.
  - `VirtualDisplay managed/shared (720x1280)` (10.987 s): created display `4`
    with `shared=[audio clipboard notifications]`, launched
    `com.coloros.calculator` via `launch_app`, captured 58,005 B PNG
    (`720x1280`), `Refresh` matched, closed. (Note: capturing a `VirtualDisplay`
    before any app renders a frame returns `422 operation_failed`.)
- **Real-device bugs fixed during Phase 2 acceptance**:
  - Windows `adb.exe` 37.0.1 `shell -T` strips `0x0d` (`\r`) from stdin and
    expands `\n` -> `\r\n` on stdout, corrupting chunked uploads and binary
    downloads. [`machine/android/guest.go`](../machine/android/guest.go) and
    [`machine/android_guest.go`](../machine/android_guest.go) now base64-tunnel
    guest stdin (and `Download` stdout) under `set -o pipefail`.
  - [`machine/android_guest.go`](../machine/android_guest.go) now discards a
    benign `Kill` race error (such as Windows `TerminateProcess: Access is
    denied.`) when `adb.exe` already terminated with an `*exec.ExitError`.
  - [`VirtualDisplayHost.java`](../tools/android-agent/src/com/gaoge/gam/agent/VirtualDisplayHost.java)
    now resolves the `com.android.shell` package context when running as
    `UID 2000` (`SHELL_UID`), avoiding `DisplayManagerService` rejecting the
    default `"android"` (`UID 1000`) system context.
- **Phase 3 standalone APK (`on_device`) live checks**:
  - Cold-launched on `KB2000` (439 ms, `arm64-v8a`, `libgamnode.so` loaded
    directly from `base.apk`, zero crash). Displayed `Worker SHA-256` matched the
    installed APK SHA-256 bit-for-bit; dark status-bar icons rendered cleanly on
    light backgrounds.
  - One-tap `仅查看` mode generated and atomically saved the pinned
    `mobile-policy.json` (1 grant, `0600`) without manual JSON editing.
  - On-demand `按需探测` in `高级与开发者` reported `Device Owner: 否`,
    `Shizuku: 未安装`, `su: 未检测到 su`.
  - Reverse tunnel over `adb reverse tcp:18792 tcp:18792` (against a local mock
    hub):
    - **Before enabling `GamAccessibilityService`** (ColorOS 14 denied
      `WRITE_SECURE_SETTINGS` and `MANAGE_APP_OPS_MODES` to `uid=2000(shell)`):
      pairing (`PAIRED name="KB2000" backends=["android"]`), WebSocket connect
      (`CONNECTED`), `GET /v1/machines` fail-closed `state=stopped`
      (`backend=android`, `terminal=false`, `arch=arm64`), and graceful
      disconnect (`DISCONNECTED`) all passed.
    - **After manually enabling `GamAccessibilityService` and single-use
      `MediaProjection` on-device** (`7/7` PASS): `ListMachines` (227 ms,
      `state=running`), `DiscoverMobiles` (242 ms, `transport=on_device`,
      `[interactive/read_only/app_sandbox]`, `model=KB2000`,
      `android=14(sdk=34)`), `OpenStrictMobile` (522 ms), `Screenshot` via
      `MediaProjection` (472 ms, 159,838 B PNG, `1080x2400`, `rot=0`),
      `Snapshot(windows)` (250 ms, 2 windows), `Snapshot(tree)` (269 ms,
      `win=788`, 10 nodes), and `Close` (219 ms).
    - **`MediaProjection` non-persistence & `AccessibilityService.takeScreenshot`
      path** (`7/7` PASS): after tapping `停止节点`, `单次屏幕共享` automatically
      returned to `未开启` (not persisted). Re-running with only
      `GamAccessibilityService` enabled passed `ListMachines` (235 ms),
      `DiscoverMobiles` (235 ms), `OpenStrictMobile` (516 ms), `Screenshot` via
      API 30+ `AccessibilityService.takeScreenshot` (563 ms, 159,633 B PNG,
      `1080x2400`, `rot=0`), `Snapshot(windows)` (284 ms, 2 windows),
      `Snapshot(tree)` (280 ms, `win=788`, 10 nodes), and `Close` (225 ms).
    - Cleanup via UI (`全部禁止` toggle + `断开并清除凭据` confirmation dialog)
      and `pairToken` non-leak into UI hierarchy passed.
- **Workbench controller live smoke (`workbench/internal/app`, PASS)**:
  - Against live Phase 2 USB `gam serve` on `KB2000` (`12.30 s`):
    `SelectMachine` (`MobileEligible=true`), `discover` (998 ms), `open`
    (`read_only`, 4.011 s, `hasLease=false`), `screenshot` (1.343 s,
    `1080x2400`), and `close` (361 ms); full JSON-marshaled snapshots contained
    zero copies of the bearer token and `gam serve` stderr remained empty.
  - Against live Phase 3 `on_device` reverse tunnel on `KB2000` (`1.76 s`):
    `SelectMachine` (`MobileEligible=true`), `discover` (236 ms,
    `transport=on_device`), `open` (`read_only`, 506 ms, `hasLease=false`),
    `screenshot` (568 ms, `1080x2400`, `takeScreenshot`), and `close` (220 ms);
    zero bearer token leaks across JSON-marshaled snapshots.

### Phase 3 automated verification (2026-12-18, mock/unit/build/lint)

- **Artifacts built**:
  - `.cache/android-agent/gam-android-agent.jar` (`android-agent-2`, 39,148 bytes,
    `sha256:8d8f34349e4e1f5b0aca6c0403963ca05145a5d7d37b8a51de92c57273554c94`;
    rebuilt after making `Framing.java` `public` for direct reuse).
  - `.cache/android-app/gam-android-node.apk` (`android-app-1`, 28,177,923 bytes,
    `sha256:fc0d529ec15d8851483641536367dbd383dc4222e96ce6e383d9143a253c805a`;
    `zipalign -c -P 16 4` passed, `apksigner verify` passed; uncompressed
    `classes.dex` 84,092 B, `lib/arm64-v8a/libgamnode.so` 13,500,392 B,
    `lib/x86_64/libgamnode.so` 14,536,584 B).
- **Quality gates (all passed)**:
  - `go run ./tools/quality fmt`
  - `go run ./tools/quality dup` (268 production Go files, 55,489 lines, 0 clones)
  - `go run ./tools/quality lint` (`0 issues.` × 2)
  - `go run ./tools/quality api` (API race and protocol contracts)
  - `go run ./tools/quality scripts` (11 shell files; 16 PowerShell files)
  - `go run ./tools/quality build` (6 `CGO_ENABLED=0` targets)
  - `go mod verify`, `go -C api mod verify`, `go -C workbench mod verify`
  - `go -C api` WASI (`wasip1/wasm`) and JS (`js/wasm`) cross-builds
  - `GOOS=android GOARCH=arm64 CGO_ENABLED=1 golangci-lint run ./cmd/gam-android-node/...` (`0 issues.`) and `llvm-nm -D` confirmed all 11 `GamNode*` and 10 `Java_com_gaoge_gam_node_NativeNode_native*` symbols exported.
  - `workbench/`: `go vet ./...`, `golangci-lint run --config ..\.golangci.yml ./...` (`0 issues.`), `go build -trimpath ./...`.
- **Race tests (`go test -race -count=1`, all passed)**:
  - Root/API: `./api/v1` (1.239 s), `./internal/mobileauth` (1.077 s),
    `./client` (6.028 s), `./machine/android` (3.260 s),
    `./internal/server -run "Mobile|Android"` (2.855 s),
    `./internal/androidnode` (1.635 s).
  - Workbench: `./internal/app` (65.405 s), `./internal/workbench` (11.620 s).
- **ADB device check**: `adb devices -l` returned empty (no physical device or
  emulator connected).

### Phase 2 automated verification (2026-12-17, mock/unit/build/lint)

- **Artifacts built**:
  - `.cache/android-agent/gam-android-agent.jar` (`android-agent-2`, 39,136 bytes,
    `sha256:982c22834b6e0001aa4efe80c9bd2a774ca34e1f082fcaadb76f5aaf293953ea`; 7
    LF-only `.java` files).
  - `.cache/quality/reports/build/gam-linux-arm64` (18,730,924 bytes,
    `sha256:e2d6d05c02798c78ce952e89573cfa05332e712450aed29eb3fd51d3f4443840`).
  - `.cache/quality/reports/build/gam-linux-amd64` (20,101,733 bytes,
    `sha256:87d51e8004ebb6525e6f36fb2d2d4ce55a49b359b3eb856373255d83eb7137a3`).
- **Quality gates (all passed)**:
  - `go run ./tools/quality fmt`
  - `go run ./tools/quality dup` (258 production Go files, 52,476 lines, 0 clones)
  - `go run ./tools/quality lint` (`0 issues.` × 2)
  - `go run ./tools/quality api` (API race and protocol contracts)
  - `go run ./tools/quality scripts` (10 shell files; 15 PowerShell files)
  - `go run ./tools/quality build` (6 `CGO_ENABLED=0` targets)
  - `go -C workbench build ./...`
  - `go -C api` WASI (`wasip1/wasm`) and JS (`js/wasm`) cross-builds
  - `go mod verify` and `go -C api mod verify`
- **Race tests (`go test -race -count=1`, all passed)**:
  - `./internal/mobileauth` (1.134 s), `./internal/daemon` (2.038 s),
    `./internal/server` (60.566 s), `./client` (6.028 s), `./cmd/gam` (25.474 s),
    `./machine/internal/mobile` (1.143 s), `./machine/android` (3.479 s), and
    `./machine -run "TestAndroidGuest|TestGuestTerminal|TestContainerFileCoding|TestGuest"`
    (13.385 s, run on commit `2b6b0c4`).
- **Local CLI smoke**: `gam-windows-amd64.exe android devices --json` returned
  `[]` (no ADB device connected at verification time), and
  `gam-windows-amd64.exe android avd list --json` returned
  `["Medium_Phone_API_36.1"]` against the local SDK `emulator.exe`. Earlier
  feasibility probe
  on the OnePlus 8T (prior to Phase 2 implementation and before disconnect)
  confirmed `gam-linux-arm64` executes `version` and `ls --workspace` under
  `/data/local/tmp` (`0500` binary, `0700` workspace) with `/dev/ptmx`
  `crw-rw-rw-`.

### Verified on physical Android 14 device (USB, Phase 1 / `android-agent-1`)

- **Host**: Windows 11 (build `26200`, `amd64`), USB ADB.
- **Device**: OnePlus 8T (`KB2000`, `...a6a3`), Android 14 (SDK 34, ColorOS 14,
  `arm64-v8a`, security patch `2024-08-05`,
  `OnePlus/OnePlus8T_CH/OnePlus8T:14/UKQ1.230924.001/R.1983865_1_2:user/release-keys`),
  `1080x2400`, `480 dpi` (`scaleFactor: 3`), `uid=2000(shell)`, non-root.
- **Agent artifact**: `.cache/android-agent/gam-android-agent.jar` (33,005 bytes,
  `sha256:6d2319206c251db755b053f99736f669b8402cbd0716357222d3473ede67016a`).
- **Go integration test** (`TestAndroidIntegration -race`, `10.65s`, PASS):
  `ListDevices`, `Discover`, `offers.Validate()`, `StartStrictSession`
  (`read_only`), `Screenshot`, `Snapshot`, and `sess.Close()` passed with zero
  race-detector findings, zero leaked ADB forwards, and zero stray `app_process`
  workers.
- **Uninterrupted `gam serve` HTTP E2E** (`51/51` checks passed in 44 s, zero
  `gam serve` stderr output, zero leaked ADB forwards or `app_process` workers):
  - `GET /v1/machines` -> `200` (246 ms, `backend: "android"`, `arch: "arm64"`,
    `terminal/browser/desktop: false`).
  - Route guards & header checks: `GET /files` -> `409`, `GET /operations/op1`
    -> `409`, `POST /start` -> `403`, legacy `POST /mobiles` -> `405`,
    unexpected `X-Desktop-Control-Token` -> `400`.
  - `GET /mobiles?include=capabilities` -> `200` (789 ms, all 3 `adb_shell`
    profiles: `read_only`, `shared`, `targeted`; `root` policy grant even with
    `--allow-android-root` was rejected on `POST /mobiles/strict` with `409
    capability_unavailable`).
  - Missing/mismatched `Content-Digest` -> `400`; `shared` requesting
    `invoke(accessibility)` -> `409`; concurrent second session -> `409`.
  - `read_only`: open `201` (2326 ms), `GET /screenshot` `200` (2264 ms,
    2,085,918 B PNG, `1080x2400`, `480 dpi`, `scaleFactor: 3`),
    `GET /snapshot` `200` (530 ms), `includeTree=true` `200` (588 ms), rejected
    control-token header (`400`), action (`400`), and control transfer (`403`),
    `DELETE -> 204` (146 ms).
  - `shared` (against `com.coloros.calculator` and `com.android.settings`): open
    `201` (2206 ms), listing redacted `control.token`, missing token -> `403`,
    missing/reused `observationId` -> `409 observation_required`, disallowed
    `launch_app` (`com.android.chrome`) -> `409 capability_unavailable`,
    `launch_app` calculator (`200`, 940 ms, `delivery: "verified"`), screenshot
    in calculator (`200`, 1015 ms, 117,172 B PNG), tree at `maxDepth=12` (`200`,
    579 ms, 75 elements — note `maxDepth=8` truncated at `drawer_layout` with 14
    elements), `tap` (`200`, 869 ms), `launch_app` settings (`200`, 949 ms),
    `swipe` (`200`, 963 ms), `key: "home"` (`200`, 1364 ms), `DELETE -> 204`
    (106 ms).
  - Ed25519 control transfer (`gam.mobile.control.v1`): missing signature ->
    `403`, wrong domain (`gam.desktop.control.v1`) -> `403`, wrong epoch ->
    `403`, `agent -> manual` (`200`, 170 ms, epoch 2), revoked `agent` token ->
    `403`, manual `snapshot` (`200`, 508 ms), handback missing manual token ->
    `400`, `manual -> agent` (`200`, 196 ms, epoch 3).
  - `targeted` (`observations: ["windows", "tree"]`): open `201` (2255 ms),
    unnegotiated `screenshot` -> `409`, `invoke(accessibility)` (`200`, 679 ms),
    `DELETE -> 204` (116 ms).
- **Physical readback checks** (against `com.coloros.calculator`):
  - `targeted invoke` on `digit_7` (`200`, 820 ms) -> `formula` read back `'7'`.
  - `shared tap` on `digit_9` (`200`, 736 ms) -> `formula` read back `'9'`.
  - `shared long_press` on `del` (700 ms; `200`, 1383 ms) -> cleared to `''`.
  - `targeted set_value` `'42'` on `formula` (`200`, 698 ms,
    `delivery: "verified"`) -> read back `'42'`.
  - `shared type(key_events_ascii)` `'34'` (`200`, 783 ms) -> read back `'34'`.
  - `shared type(accessibility_set_text)` `'12'` without an actively
    input-focused `EditText` failed closed with `409 element_stale`
    (`delivery: "not_delivered"`).
- **Real-device bug fixed during verification**: `startDriverProcess` previously
  bound `adb shell app_process` to the session context; because `DELETE` calls
  `c.cancel()` before `c.close()`, `exec.CommandContext` killed `adb` before the
  graceful `close` handshake finished and returned `503`. Decoupling the worker
  process onto its own driver-owned context in
  [`machine/android/driver.go`](../machine/android/driver.go) resolved all three
  `DELETE` paths to `204`.

### Verified on local Android 16 AVD

- **Host**: Windows 11 (build `26200`, `amd64`), NVIDIA GeForce RTX 2070, WHPX,
  Android Emulator `36.2.12.0` (build `14214601`).
- **Guest**: `Medium_Phone_API_36.1`,
  `google/sdk_gphone64_x86_64/emu64xa:16/BP41.250916.009.A1/14246511:user/release-keys`,
  Android 16 (SDK 36), `1080x2400`, `420 dpi` (`scaleFactor: 2.625`),
  `uid=2000(shell)`, non-root.
- **Agent artifact**: `.cache/android-agent/gam-android-agent.jar` (33,005 bytes,
  `sha256:6d2319206c251db755b053f99736f669b8402cbd0716357222d3473ede67016a`).
- **Phase 0 direct socket probe** (`-gpu host -no-snapshot-save`, 48s):
  - `--mode=root` under `UID 2000` exited `2`.
  - Wrong-token `hello` rejected with EOF; second client after valid `hello`
    rejected with EOF; duplicate `hello` returned `invalid_request`.
  - `state` (491.0 ms): `locked=false`, `secure=false`, `uiAutomationConnected=true`.
  - `screenshot` #1 (1135.6 ms, 452,861 B) and #2 (841.7 ms, 407,242 B) valid
    PNGs (baseline `adb exec-out screencap -p`: 1182.5 ms, 493,456 B).
  - `snapshot` windows (243.7 ms, 1 window) and tree (349.5 ms, 5 elements).
  - `stop` (`released: true`), `close` (`reclaimed: true`), exit `0`.
- **Phase 1 Go integration test** (`TestAndroidIntegration -race`, `4.35s`, PASS):
  - `ListDevices`, `Discover`, `offers.Validate()`, `StartStrictSession`
    (`read_only`), `Screenshot`, `Snapshot`, and `sess.Close()` passed with zero
    race-detector findings and zero cleanup errors.
  - Lockscreen fail-closed behavior was also observed live when
    `KeyguardServiceDelegate` reported `showing=true`: `StartStrictSession`
    rejected with `mobile_locked`.
- **Phase 1 `gam serve` HTTP checks** (Windows `gam-windows-amd64.exe` against
  live AVD across two fresh boots due to the pre-existing emulator hang noted
  below):
  - `GET /v1/machines` -> `200` (`backend: "android"`, `terminal/browser/desktop: false`).
  - Route guards: `GET /files` -> `409`, `POST /start` -> `403`, legacy
    `POST /mobiles` -> `405`.
  - `GET /mobiles?include=capabilities` -> `200` (1 `read_only` profile, primary
    display `1080x2400`, device metadata).
  - Missing `Content-Digest` on `POST /mobiles/strict` -> `400`.
  - `POST /mobiles/strict` -> `201` (`read_only`, `adb_shell`, empty `actions: []`,
    `activePackage: "com.google.android.apps.nexuslauncher"`).
  - `GET /screenshot` -> `200` (1,232,367 B valid PNG, `X-Mobile-Width: 1080`,
    `X-Mobile-Height: 2400`, `X-Mobile-Rotation: 0`, `X-Mobile-Observation-Id`).
  - `GET /snapshot` -> `200` (529 ms, 1 window) and
    `GET /snapshot?includeTree=true&windowId=1&maxDepth=6&maxElements=120` ->
    `200` (728 ms, 16 elements).

### Known gaps and unverified items

- **Emulator host stability**: On this Windows 11 `26200` WHPX host, Android
  Emulator `36.2.12.0` (which logs a pre-existing warning that `android-36.1`
  expects `VulkanVirtualQueue`, reproduced in `emulator.log` since 2026-11-14)
  hits `ERROR | detected a hanging thread 'QEMU2 main loop'` roughly 25–45 s
  after boot completes, including when launched via the official `android` CLI.
  Because of that hang, `GET /screenshot` and `GET /snapshot` + `includeTree`
  succeeded on separate fresh boots rather than one uninterrupted `gam serve`
  run, and `DELETE /mobiles/{session}` -> `204` was verified via `httptest`
  (`internal/server/mobile_test.go`) while live `sess.Close()` / driver teardown
  was verified in `TestAndroidIntegration -race`.
- **Phase 2 live-device gaps**: No rooted Android device is available locally.
  The following remain verified by unit/mock tests and cross-builds only,
  **not** yet on a live Android device:
  - `VirtualDisplay` `managed` + `isolated` (note: `managed` + `shared`
    `720x1280` + `launch_app` + screenshot passed on OnePlus 8T).
  - Live `root` (`UID 0`) discovery, `su 0` / `su -c` launch, `stop_app`,
    `pm_clear`, and `settings_put` execution/readback (non-root `root`-tier
    omission and `409 capability_unavailable` rejection passed live).
  - Live `gam android pair` (wireless TLS pairing) and `gam android avd start` /
    `stop`.
- **Tooling gap**: `govulncheck` is not installed in `%PATH%`, so
  `go run ./tools/quality security` could not complete beyond `go mod verify`.
- **Remaining Phase 1 real-device gaps**: Live `FLAG_SECURE` screenshot blocking,
  live screen-rotation `orientation_changed` invalidation, and
  `type(accessibility_set_text)` against an actively input-focused `EditText`
  were not exercised on the physical phone (covered by Go `-race` unit/mock
  tests). Wireless TLS mDNS (`tls_mdns`), plaintext `tcp` opt-in, and
  Linux/macOS host `adb` runs remain unverified live (unit-tested and
  cross-compiled only).
- **Phase 3 unverified items**:
  - Standalone APK (`gam-android-node.apk`) live `FLAG_SECURE` screenshot
    blocking, writable `on_device` actions (only `read_only` was exercised live),
    Android 15+ single-use `MediaProjection` (verified on Android 14), Android
    17+ Advanced Protection, real WAN `netd` DNS/TLS over `tunnel.Run` (only
    `adb reverse` loopback was tested), and `build-android-app.sh` execution on
    Linux/macOS (only syntax/shellcheck/shfmt and the Windows `.ps1` build ran).
  - Standalone APK `root` / `Shizuku` / `device_owner` execution is intentionally
    not advertised or implemented (use host-managed ADB for Phase 2 `root`).
  - Workbench mobile **GUI** is verified only via offline `-race` HTTP fixtures
    and MyGo's in-memory `ui.Tester` (not real native window rendering, Windows
    DPI scaling, or IME); the underlying `app.Controller` was verified live
    against the OnePlus 8T over both USB `gam serve` and the `on_device` reverse
    tunnel.
  - Android Developer Verification / production Play signing (only an ephemeral
    local debug keystore was used).
- **Deferred / unverified downstream work**: `uinput_tap` / `uinput_swipe`
  native helper (requires a rooted device to verify kernel `/dev/uinput`
  `ioctl` structs), `device_owner` and `system_privileged` executors, Redroid /
  Cuttlefish lifecycle management, and live end-to-end verification of the
  downstream `Gaoge` (`backend` + `agent-server` + `frontend`) stack against a
  running PostgreSQL instance and a physical Android device.
