package workbench

import (
	"errors"
	"testing"

	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

type terminalTestActions struct {
	app.WorkflowActions
	opened, closed int
	cols, rows     int
	err            error
}

func (a *terminalTestActions) ConnectAsync(_ app.Profile, done func(error)) { done(nil) }
func (a *terminalTestActions) RediscoverLocal()                             {}
func (a *terminalTestActions) Refresh()                                     {}
func (a *terminalTestActions) Disconnect()                                  {}
func (a *terminalTestActions) SelectMachine(string)                         {}
func (a *terminalTestActions) OpenTerminal(cols, rows int) error {
	a.opened++
	a.cols, a.rows = cols, rows
	return a.err
}
func (a *terminalTestActions) CloseTerminal()                         { a.closed++ }
func (a *terminalTestActions) TerminalCurrent(*app.TerminalConn) bool { return true }

func TestTerminalEligibilityUsesRunningCapability(t *testing.T) {
	snapshot := app.Snapshot{Configured: true, Machines: []app.Machine{
		{ID: "running-terminal", State: "running", Terminal: true},
		{ID: "stopped-terminal", State: "stopped", Terminal: true},
		{ID: "running-no-terminal", State: "running"},
	}}
	if !terminalEligible(snapshot, "running-terminal") {
		t.Fatal("running terminal-capable machine was rejected")
	}
	for _, id := range []string{"", "stopped-terminal", "running-no-terminal", "missing"} {
		if terminalEligible(snapshot, id) {
			t.Fatalf("ineligible machine %q was accepted", id)
		}
	}
}

func TestTerminalStatusSeparatesExitDisconnectAndClose(t *testing.T) {
	if got := terminalStatus(app.TerminalState{Outcome: app.TerminalOutcome{Err: errors.New("socket")}}); got != "连接已断开" {
		t.Fatalf("disconnect status = %q", got)
	}
	if got := terminalStatus(app.TerminalState{Outcome: app.TerminalOutcome{Closed: true}}); got != "终端已关闭（未观察到进程退出）" {
		t.Fatalf("close status = %q", got)
	}
	if got := terminalStatus(app.TerminalState{Outcome: app.TerminalOutcome{Result: &machineResult}}); got != "进程已退出 · 退出码 7 · 信号 TERM · GAM 报告已取消" {
		t.Fatalf("exit status = %q", got)
	}
}

func TestTerminalControlsUseInjectedActionsWithoutLoadingNativeLibrary(t *testing.T) {
	state := ui.NewSignalFunc(app.Snapshot{
		Configured: true, SelectedMachine: "m-1",
		Machines: []app.Machine{{ID: "m-1", State: "running", Terminal: true}},
		Terminal: app.TerminalState{Opening: true, MachineID: "m-1"},
	}, nil)
	selected := ui.NewSignal("m-1")
	actions := &terminalTestActions{}
	tt := ui.NewTester(func() {
		binding := &terminalBinding{term: ui.NewSignal[*terminal.Terminal](nil), error: ui.NewSignal("")}
		terminalPanel(state, selected, actions, binding)
	}, 1000, 500)
	defer tt.Close()
	if !tt.HasText("打开终端") || !tt.HasText("关闭终端") || !tt.HasText("正在连接终端…") {
		t.Fatalf("terminal controls = %q", tt.Texts())
	}
	if err := tt.Click("关闭终端"); err != nil {
		t.Fatal(err)
	}
	if actions.closed != 1 {
		t.Fatalf("close action called %d times", actions.closed)
	}
	state.Set(app.Snapshot{
		Configured: true, SelectedMachine: "m-1",
		Machines: []app.Machine{{ID: "m-1", State: "running", Terminal: true}},
	})
	if err := tt.Click("打开终端"); err != nil {
		t.Fatal(err)
	}
	if actions.opened != 1 || actions.cols < 1 || actions.rows < 1 {
		t.Fatalf("open action = %d, %dx%d", actions.opened, actions.cols, actions.rows)
	}
	// No call to terminal.New: this test exercises native UI layout and
	// actions without loading Ghostty or opening a GAM WebSocket.
}

var machineResult = v1.ProcessResult{ExitCode: 7, Signal: "TERM", Cancelled: true}
