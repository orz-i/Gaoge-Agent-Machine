# Workbench acceptance

## Automated checks

The workbench is a separate Go module in `desktop/`; it builds the native window and
uses the shared authenticated GAM client. It does not start a service, install a
daemon, run a host shell, or publish/sign an installer. The portable build script
uses a temporary workspace `desktop/bin/` to build a GAM CLI that matches the
checkout, invoke pinned MyGo beta.9, validate the plugin DLL hash and executable
build information, and create a local ZIP. No host service action is part of it.

Checks executed for this integration are recorded below after the final validation
run. CI is split into a Windows native/tester and package-validation job plus
Linux/macOS compile-only jobs. Compile-only jobs do not claim native UI acceptance.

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
  retain the machine ID and task ID and query that known ID explicitly; automatic
  restart recovery is not implemented.
- File operations use workspace-relative remote paths and explicit local file
  paths. The native picker, large interrupted transfers, and filesystem behavior
  on real hosts require the manual verification above.
- Machine lifecycle management, workspaces, file operations, durable task submit,
  query/cancel and output recovery are client requests to an already-running GAM
  service. The desktop app does not install or control that service.
