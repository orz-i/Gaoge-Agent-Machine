# `@gaoge/agent-machine-browser`

Standalone **In-Browser Local Machine** runtime for Gaoge Agent Machine (GAM).
Version `0.1.0` (`private: true`, independently versioned from the Go `cmd/gam`
binary release matrix).

Design rationale and feasibility baseline: [docs/BROWSER_WASM_EVALUATION.md](../docs/BROWSER_WASM_EVALUATION.md)
and [docs/PLAN.md](../docs/PLAN.md#11-browser-machinein-browser-local-wasm2026-12-02-基线).

## Scope and boundaries

- Runs locally inside a browser page for same-origin web apps/agents.
- Does **not** compile Go `machine/` to `js/wasm`, does **not** run `gam serve`
  in the browser, and does **not** open reverse tunnels or CORS endpoints to a
  local Go Machine Service.
- Honors browser tab lifecycles honestly: reloading or closing the tab stops
  in-flight workers, and subsequent `queryOperation` calls report `unknown`
  without automatic replay.

## Architecture and tiers

All three tiers are created through `BrowserMachineManager` (`src/index.ts`) and
share:

- Read-only capability probing (`probeCapabilities` for COI/SAB, OPFS,
  `FileSystemSyncAccessHandle`, Web Locks, and WebAssembly features).
- **OPFS Workspace** (`WorkspaceManager` / `WorkspaceHandle`): path-traversal
  containment, 256 MiB single-file limit, and cross-tier `navigator.locks`
  exclusive write locks.
- **OPFS Operation Store** (`OperationStore`): separate state directory outside
  the workspace, `worker_token` fencing, 8 MiB per-stream output truncation, and
  Web Locks liveness detection.
- **SHA-256 `BundleCache`** and **`LinuxImageCache`** backed by OPFS.

| Tier | Backend | COI / SAB required | Highlights |
|---|---|---|---|
| Tier 1 | `browser-wasi` | No | Dedicated Worker + `worker.terminate()` hard cancel; WASI Preview 1 synchronous VFS (`SyncAccessHandle`), built-in QuickJS-WASM, opt-in Pyodide |
| Tier 2 | `browser-posix` | Yes | Pluggable `PosixRuntimeAdapter` (`BuiltInPosixAdapter` POSIX shell + WASI/QuickJS pipelines, `WasmerPosixAdapter`, zero-commercial-dependency `WebContainerPosixAdapter`) + `BrowserPosixTerminal` |
| Tier 3 | `browser-linux` | Yes | Pluggable `LinuxVmEngine` (`V86LinuxEngine` with Virtio-9P sync, `Container2WasmEngine`) + `BrowserLinuxTerminal` (`@xterm/xterm`) |

The built-in WASI P1 runner enforces `maxMemoryPages` (64 KiB per page) before
instantiation by adding or tightening the module's memory maximum. The engine
then rejects `memory.grow` beyond that cap with `-1`, including in Wasm start
sections; an excessive initial size is rejected before allocation. Smaller
module-declared maxima are preserved. With a configured limit, only a single
module-defined, unshared wasm32 memory is supported; imported, shared, memory64,
and multi-memory declarations fail closed. This limits linear memory, not total
browser/Worker memory or the separate QuickJS/Pyodide heaps.

## Wire contract alignment

Types and limits in [`src/types.ts`](src/types.ts) (`MAX_UPLOAD_BYTES`,
`MAX_OPERATION_INPUT`, `MAX_OPERATION_OUTPUT`, `MAX_OUTPUT_CHUNK`, `WireCommand`,
`WireTerminalSize`, `WireMachine`, `OperationState`, `OperationReceipt`) are
validated against the canonical Go protocol schema at
[`../api/v1/schema.json`](../api/v1/schema.json) by automated unit tests.

## Entrypoints (`package.json`)

- `.` — main SDK (`BrowserMachineManager`, machines, workspaces, operations,
  capabilities, adapters, engines, wire helpers)
- `./wasi/worker-entry.js` — Dedicated Worker entrypoint for `browser-wasi`
- `./posix/worker-entry.js` — Dedicated Worker entrypoint for `browser-posix`

## Development and tests

```sh
cd web
npm ci
npm run typecheck
npm run build
npm run test:unit
npm run test:e2e
# Or run all four checks together:
npm test
```

## Validation status

- Verified on Windows 11 Microsoft Edge (unit suite + Playwright real-browser
  E2E across Tier 1, Tier 2, Tier 3, and cross-tier OPFS workspace handoff).
- Follow-up validation: Firefox and Safari real-browser matrix, real Linux
  `bzImage`/`initrd` boot/CPU/OOM benchmarks under `V86LinuxEngine`, and
  commercial licensing review if opting into WebContainers or CheerpX SDKs.
