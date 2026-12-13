# Native workbench layout review

Reviewed on Windows with MyGo v1.0.0-beta.9 `ui.Tester`, based on
`66e050fad2fbd8c48651addfa2af31ddcc3b33c2`.

The matrix uses 900×640 and 1180×780 logical DIPs, each at Tester scale
1, 1.25, 1.5 and 2. It covers 48 scenarios: 30 machines, the standalone
and embedded file views, tasks, connection setup and machine removal.
Rendered images and accessible bounds were checked together with pointer
and wheel interactions.

One defect was found: at 900×640 the task table's machine and state columns
had raw widths of -1 DIP and empty accessible bounds. Their headers and
values disappeared. Reserving 180 and 200 DIPs for these columns, while
letting the task ID column fill the remaining space, restores all three
columns. The regression checks headers and values at the default size and
after resizing to the minimum, at all four scales.

The other reviewed flows remained reachable: the machine list scrolls to
and selects row 30; file transfer, search and patch controls work after
scrolling; task output and cancellation controls are reachable after
scrolling; connection fields/buttons and removal confirmation accept
pointer interaction. Actions use injected fakes. No services are started.

Evidence is retained outside Git in
`D:/Gaoge-Agent-Machine-layout-continuation/workbench/bin/visual-review/`:

- Before/after: `min-任务-1-top.png` and `after-min-任务-1-top.png`.
- Full scale examples: `after-min-任务-2-top.png`,
  `after-min-任务-1.5-actions.png`, `after-min-连接-2-top.png`,
  `after-min-移除-1.25-top.png`.
- Eight contact sheets: `sheet-{min,default}-{1,1.25,1.5,2}.png`.
  Rows show machines/files/tasks, connection/removal/embedded files,
  scrolled machines/files/task actions, then search/patch/task output.
- Bounds and interactions: `baseline-probe.log`, `after-probe.log`.
  The baseline probe's task click failure followed scrolling past the
  action row; it is not evidence of an unreachable button. The final
  probe checks the action row before continuing to the output area.
- The ignored `layout_review_probe_test.fixture` runs via `overlay.json`;
  the overlay reads the original visual fixture from the preserved
  `D:/Gaoge-Agent-Machine-visual-review` worktree.

Passed from `workbench/`: `go test ./internal/workbench -count=1`,
`go vet ./...`, and
`D:/Gaoge-Agent-Machine/.cache/quality/bin/golangci-lint.exe run --config ../.golangci.yml ./...`
(0 issues). Formatter diff and Git whitespace checks were clean.
The final 48-scenario probe passed with
`go test -overlay bin/visual-review/overlay.json ./internal/workbench -run '^TestWorkbenchLayoutProbe$' -count=1 -v`.

Tester scale changes raster pixels per DIP; these checks do not constitute
manual acceptance of Windows DPI changes, IME composition, multiple
monitors, native file pickers or operations against a real GAM service.
