# Workbench acceptance

## Automated checks

The workbench is a separate Go module in `desktop/`; it builds the native window and
uses the shared authenticated GAM client. It does not start a service, install a
daemon, run a host shell, or publish/sign an installer. The portable build script
uses the ignored build directory `desktop/bin/` to build a GAM CLI that matches the
checkout, invoke pinned MyGo beta.9, validate the plugin DLL hash and executable
build information, and create a local ZIP. No host service action is part of it.

The following baseline checks passed on Windows amd64 on 2026-12-10 after integrating
the reviewed local-only service stage. The default compiler was Go 1.27.4. Root
`go.mod`/`go.sum`, desktop module dependencies, and strict lint settings are unchanged.

| Scope | Executed check | Result |
| --- | --- | --- |
| Root | `go test -count=1 ./...` | Pass |
| Root quality | `go run ./tools/quality lint` with the pinned cached tools on `PATH` | Pass, zero issues; formatting and workflow checks included |
| Scripts | `./scripts/check-scripts.ps1 -BinDirectory D:/Gaoge-Agent-Machine/.cache/quality/bin` | Pass, 9 shell and 14 PowerShell files |
| Core minimum compiler | `GOTOOLCHAIN=local` with cached Go 1.26.11, `go test -count=1 ./...` | Pass |
| Core service integration | `go test -count=1 ./cmd/gam ./internal/connectstate ./internal/daemon ./internal/server ./client` | Pass |
| Core service race checks | `go test -race -count=1 ./cmd/gam ./internal/connectstate ./internal/daemon` | Pass |
| Desktop module | `go test -count=1 ./...` and `go vet ./...` from `desktop/` | Pass |
| Desktop race checks | `go test -race -count=1 ./internal/app ./internal/workbench` | Pass |
| Desktop strict lint | `golangci-lint run --config ../.golangci.yml ./...` | Pass, zero issues |
| Lifecycle regression repetition | Six affected machine/file/task tests, `go test -race -count=50` | Pass |
| Pinned native terminal plugin | `go test github.com/egoist/mygo/plugins/terminal -run 'TestKeys\|TestPaint' -count=1` | Pass |
| Windows desktop | `go build -trimpath -o bin/gam-workbench.exe ./cmd/gam-workbench` | Pass |
| Foreign desktop compilation | `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build ./...`; `GOOS=darwin GOARCH=arm64 CGO_ENABLED=0 go build ./...` | Pass; compiled only, no foreign execution |
| Portable Windows amd64 | `./scripts/build-workbench.ps1 -Arch amd64` | Pass; matching CLI/UI build information, pinned DLL, resources, licenses and ZIP verified |

These rows retain the earlier baseline results. The receipt fix and documentation
update below did not rerun the full cross-platform/build/package gates or rebuild
the portable archive; they do not establish a new interface-layout acceptance result.

The minimum compiler executable was
`C:/Users/mouta/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.11.windows-amd64/bin/go.exe`.
The lifecycle repetition used this exact selection from `desktop/`:

```powershell
go test -race -count=50 -run 'TestWorkflow(RegressionMachineLifecycleRetainsWorkspace|LifecycleAndWorkspacesUseExactTargets|RegressionFilesAndLocalTransfer|FilesTransferSearchPatchAndBounds|TaskUnknownCancelQueryAndNoReplay|RegressionCancelRequiresObservedOutcome)$' ./internal/app
```

Portable output is `desktop/bin/portable/gam-workbench-windows-amd64.zip`, with
`BUNDLE.json` next to the executables in `desktop/bin/portable/windows-amd64/`.
The pinned Ghostty DLL SHA-256 is
`53e8e2dd979702e8f2c48107af19be5a76efc2e88eb7cf1097218e899665da41`.
Generated executables, staging files and archives are ignored and are not committed.

Earlier checks exposed incorrect Docker capability fixtures, cancellation expectations,
unchecked fixture writes, a WebSocket fixture outliving its test, and lifecycle waits
that could accept an earlier polling snapshot. Those were corrected; waits use channel
synchronization or a published busy revision followed by a later completion revision.
An initial concurrent full root run on both compilers also hit the existing tunnel
test's `tunnel request body buffer exceeded` response during its 20 MiB simultaneous
transfer. Subsequent full root runs passed on both compilers; the tunnel queue limits
were not changed. This intermittent failure is recorded rather than claimed fixed.

## Real local service and controller acceptance

On the same Windows amd64 / Go 1.27.4 host, the real CLI acceptance first exposed a
desktop identity mismatch: `local` is the API route alias, while durable local
receipts carry the workspace identity as both MachineID and Generation. Commit
`77b6752` accepts that first identity pair from the authenticated local route and
pins it for later receipts, retaining ID, target and generation checks and the
observed terminal result. Workspace identities can exceed 128 bytes. The durable
core identity and receipt contents were not changed.

The updated test submits once through `firstController.SubmitTask`, retaining its
generated ID. It consumes initial output through the real API/SSE, then closes the
first controller and client to exercise the window lifecycle without opening a GUI.
After rediscovering the same service process, it creates a fresh client and a
controller with an empty task index. The client queries the original ID as still
running and resumes stdout/stderr at the consumed byte offsets. After release, the
original receipt reaches `failed` with exit code `23`; ID, MachineID, Generation
and AcceptedAt remain unchanged, output is neither replayed nor skipped, and the
counter side effect is exactly `once\n`. The fresh controller then tracks that ID
and recovers its final receipt and retained output. Formal management status,
unauthenticated-request rejection and Unicode file upload/download/search/patch
also pass.

Build from the repository root, then run from `desktop/`:

```powershell
go build -mod=readonly -o desktop/bin/gam-acceptance.exe ./cmd/gam
cd desktop
$env:GAM_WORKBENCH_SERVER_BINARY = (Resolve-Path ./bin/gam-acceptance.exe).Path
go test -mod=readonly ./internal/app -run '^TestLocalServiceAcceptance$' -count=1 -v
go test -race -mod=readonly ./internal/app -run '^TestLocalServiceAcceptance$' -count=1 -v
Remove-Item Env:GAM_WORKBENCH_SERVER_BINARY
```

Both acceptance commands passed. The full app tests, app vet, full app race with
the acceptance enabled, strict desktop lint (zero issues), cached actionlint and
root `go run -mod=readonly ./tools/quality lint` also passed. Without the environment
variable, this opt-in test was confirmed to skip. The integration coordinator
separately ran `govulncheck ./...` over the desktop module using an explicit
Go 1.27.4 driver and reported `No vulnerabilities found`.

The harness starts only an owned foreground `gam connect --local-only` process,
using temporary workspace/private state directories and an ephemeral loopback port.
It verifies authenticated shutdown and stopped discovery facts, reaps that process,
and uses the exact known operation ID for failure cleanup. It neither installs an
OS service nor changes the user's default state/configuration or creates tunnel
credentials. This is real local service/controller acceptance, separate from
installed-service, login/autostart and manual GUI acceptance.

CI retains strict desktop lint, Windows native/tester and package validation, plus
Linux/macOS compile-only jobs. Commit `620f77b` adds a root CLI build from the current
checkout and a Windows `TestLocalServiceAcceptance` race step; only that test step
sets `GAM_WORKBENCH_SERVER_BINARY` to the absolute executable path. The workflow and
its build/test commands passed locally. Hosted CI has not run for these changes;
compile-only jobs do not claim native UI acceptance.

## Manual Windows checks not performed

- IME composition and committed text in the terminal.
- 125–200% DPI and transitions between monitors with different scale factors.
- Multiple-monitor positioning and resizing.
- Native system file picker and file transfer with representative files.
- GUI accessibility tree and keyboard-only navigation with assistive technology.
- OS service installation and installed-service start/stop/restart, boot/logon
  autostart, and account login flows.
- Docker/WSLC guest and manual end-to-end GUI terminal/file/task flows. The real
  local API/controller file/task checks above do not establish GUI or layout acceptance.
- Production signing and distribution.

No screenshots or manual-test results are asserted by this document.

## Lifecycle and current limits

- Management polling, local discovery, file reads, terminal transport, and output
  observation are process/window scoped. Closing the workbench cancels those
  workers and closes the PTY; it does not send a task-cancel request. A server-side
  durable task may continue after the window closes.
- Profile tokens are held in memory only. No profile, credential, task index,
  command, or output is persisted by the workbench.
- The task list is an in-memory index of at most 200 tasks submitted or queried in
  the current connection session. The server exposes no task-list endpoint. After
  disconnect, profile switch, or window close, recovery requires the operator to
  retain the machine ID and task ID and query that known ID explicitly. A persistent
  automatic task index and restart recovery are not implemented in this phase.
- File operations use workspace-relative remote paths and explicit local file
  paths. Unicode file API operations passed against the temporary real local
  service. The native picker, large interrupted transfers and representative
  filesystem behavior still require the manual verification above.
- Machine lifecycle management, workspaces, file operations, durable task submit,
  query/cancel and output recovery are client requests to an already-running GAM
  service. The desktop app does not install or control that service.

## First run

From PowerShell in the extracted portable bundle, run:

```powershell
.\gam.exe connect --local-only --workspace 'D:\trusted-workspace'
```

Replace the example with an existing trusted workspace. Keep the foreground CLI
terminal open, then open `gam-workbench.exe`. The default `os.UserConfigDir()/gam` state directory
allows automatic authenticated discovery; use “重新发现本机 GAM” if the listener
starts later. A custom `--state-dir` requires a manual desktop connection.
An operator can explicitly add `--daemon` for background service installation.
Installation and `gam daemon start/stop/restart/status` remain CLI operations.
The workbench never performs these actions automatically. Installed-service
installation/control and boot/logon autostart were not exercised; the real-service
acceptance above started and shut down only its owned temporary foreground process.
