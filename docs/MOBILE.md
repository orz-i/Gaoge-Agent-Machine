# Android Mobile Support (Phase 1)

Android devices are exposed as GAM-managed compute targets (`backend: "android"`,
`os: "android"`) controlled by a host running `gam serve` or `gam connect` over
ADB. GAM does not port `workbench` to Android, and iOS is out of scope.

Mobile sessions are **strict-only** and **HTTP-only** (no legacy fallback route
and no WebSocket screencast). They reuse the same `Content-Digest` validation,
one-shot `observationId` consumption, `machine/internal/control.Lease`
semantics, and `verified` / `unverified` / `not_delivered` / `outcome_unknown`
delivery reporting as negotiated desktops (see [API.md](API.md) and
[COMPUTER.md](COMPUTER.md)).

## Phase 1 scope

- **Topology**: Host-managed Android over ADB (`usb`, `tls_mdns`, `emulator`,
  and opt-in `tcp`). Virtual Android sandboxes (AVD/Cuttlefish/Redroid lifecycle
  management) are Phase 2; a standalone on-device Android app is Phase 3.
- **Session surface**: Negotiated GUI sessions on primary display `0`
  (`target: "interactive"`) with `inputPolicy` in `read_only`, `targeted`, or
  `shared`.
- **Privilege execution**: Phase 1 executes `adb_shell` (`UID 2000`) only.
  Non-`adb_shell` tiers (`app_sandbox`, `device_owner`, `root`,
  `system_privileged`) exist in the protocol and policy skeleton for future
  phases, and [`Backend.StartStrictSession`](../machine/android/backend.go)
  rejects them with `capability_unavailable`.
- **Disabled machine surfaces**: On Android machines, `terminal`, `browser`, and
  `desktop` are reported as `false`. Files, operations, events, terminals,
  browsers, and desktops return `409 disabled`; lifecycle mutations (`start`,
  `stop`, `remove`) return `403 denied`; legacy `POST /mobiles` returns `405`.
  `VirtualDisplay` (`target: "managed"`, `inputPolicy: "isolated"`), Files,
  Terminal, and Durable Operations are deferred to Phase 2.
- **Downstream independence**: Only `Gaoge-Agent-Machine` is modified in Phase 1.
  The Workbench GUI and downstream `Gaoge` backend capability enums do not yet
  surface Android machines.

## Privilege tiers

The wire protocol and policy file use an explicit `privilegeTier` enum instead
of a `privileged` boolean
([`api/v1/mobile_strict.go`](../api/v1/mobile_strict.go)). Profile matching is
exact: a request never silently upgrades or downgrades across tiers.

| Tier | Intent | Runtime gate | Phase 1 execution |
|---|---|---|---|
| `app_sandbox` | On-device unprivileged app | Policy only | Not implemented (Phase 3) |
| `adb_shell` | Host ADB shell (`UID 2000`) | `--allow-android` + policy | **Supported** |
| `device_owner` | Managed Device Owner | `--allow-android-device-owner` + policy | Policy skeleton only (rejected at start) |
| `root` | Privileged `UID 0` (`uinput_*`, `settings_put`, `stop_app`, `pm_clear`) | `--allow-android-root` + policy | Policy skeleton only (Phase 2) |
| `system_privileged` | Priv-app / system partition | Denied (no CLI flag in Phase 1) | Policy skeleton only |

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
  `workerVersion` (`android-agent-1`), `workerSha256`, `transport`, `expiresAt`,
  and the exact accepted `MobileProfile`. Writable grants (`targeted`, `shared`)
  additionally require `operatorPublicKey` and non-empty `allowedPackages`.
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
      "workerVersion": "android-agent-1",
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

## Verification record (2026-12-17)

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
- **Writable paths on real devices**: `targeted`, `shared`, `type`, `tap`,
  `long_press`, `swipe`, `key`, `launch_app`, `FLAG_SECURE` blocking, rotation
  invalidation, and Ed25519 control transfer were verified via Go `-race` unit,
  mock-driver, and `httptest` suites—not yet executed against a live device.
- **Other transports & devices**: Physical USB Android devices, wireless TLS
  mDNS (`tls_mdns`), plaintext `tcp` opt-in, and Linux/macOS host `adb` runs are
  unverified live (only unit-tested and cross-compiled).
- **Deferred work**: Live `root` execution, `VirtualDisplay` (`managed` /
  `isolated`), Files, Terminal, Durable Operations, AVD/Cuttlefish/Redroid
  lifecycle management, standalone on-device app, Workbench UI, and downstream
  `Gaoge` capability enum updates.
