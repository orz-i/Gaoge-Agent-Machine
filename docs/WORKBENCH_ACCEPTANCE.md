# Workbench acceptance

## Automated checks

The workbench is a separate Go module in `desktop/`; it builds the native window and
uses the shared authenticated GAM client. It does not start a service, install a
daemon, run a host shell, or publish/sign an installer. The portable build script
uses the ignored build directory `desktop/bin/` to build a GAM CLI that matches the
checkout, invoke pinned MyGo beta.9, validate the plugin DLL hash and executable
build information, and create a local ZIP. No host service action is part of it.

The following checks passed on Windows amd64 on 2026-12-10 after integrating the
reviewed local-only service stage. The default compiler was Go 1.27.4. Root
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

CI includes strict desktop lint in the independent Windows native/tester and
package-validation job, plus Linux/macOS compile-only jobs. CI configuration was
checked locally; hosted CI was not run during this integration. Compile-only jobs
do not claim native UI acceptance.

## Manual Windows checks not performed

- IME composition and committed text in the terminal.
- 125–200% DPI and transitions between monitors with different scale factors.
- Multiple-monitor positioning and resizing.
- Native system file picker and file transfer with representative files.
- GUI accessibility tree and keyboard-only navigation with assistive technology.
- Real GAM management service, Docker/WSLC guest, and end-to-end terminal/file/task flows.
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
  paths. The native picker, large interrupted transfers, and filesystem behavior
  on real hosts require the manual verification above.
- Machine lifecycle management, workspaces, file operations, durable task submit,
  query/cancel and output recovery are client requests to an already-running GAM
  service. The desktop app does not install or control that service.

## First run

From the extracted portable bundle, run
`gam connect --local-only --workspace DIR` with an existing trusted workspace,
then open `gam-workbench.exe`. The default `os.UserConfigDir()/gam` state directory
allows automatic authenticated discovery; use “重新发现本机 GAM” if the listener
starts later. A custom `--state-dir` requires a manual desktop connection.
An operator can explicitly add `--daemon` for background service installation.
Installation and `gam daemon start/stop/restart/status` remain CLI operations.
No actual host service installation or control was exercised by this integration.
