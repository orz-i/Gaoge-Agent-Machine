package workbench

import (
	"fmt"
	"testing"

	"github.com/egoist/mygo/ui"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

func TestWorkbenchTaskColumnsAtSupportedSizes(t *testing.T) {
	for _, scale := range []float32{1, 1.25, 1.5, 2} {
		t.Run(fmt.Sprintf("scale-%g", scale), func(t *testing.T) {
			snapshot := nativeRegressionSnapshot()
			task := app.Task{
				ID: "fixture-task-unknown-cancelling", MachineID: snapshot.SelectedMachine,
				CancelPending: true, Unconfirmed: true, Receipt: v1.OperationReceipt{State: v1.OperationUnknown},
			}
			snapshot.Tasks, snapshot.SelectedTask = []app.Task{task}, task.Key()
			state := ui.NewSignalFunc(snapshot, nil)
			tt := ui.NewTester(func() { render(state, &nativeRegressionActions{}) }, 1180, 780)
			t.Cleanup(tt.Close)
			tt.SetScale(scale)
			nativeClick(t, tt, "任务")
			checkTaskColumns(t, tt, task)
			tt.Resize(900, 640)
			checkTaskColumns(t, tt, task)
		})
	}
}

func checkTaskColumns(t *testing.T, tt *ui.Tester, task app.Task) {
	t.Helper()
	table, found := tt.AccessNamed("本次会话任务列表")
	if !found || table.Bounds.Empty() {
		t.Fatal("task list is not visible")
	}
	for _, column := range []struct{ title, value string }{
		{"任务 ID", task.ID}, {"机器 ID", task.MachineID}, {"状态", taskState(task)},
	} {
		for _, want := range []struct {
			role ui.AccessRole
			name string
		}{{ui.RoleColumnHeader, column.title}, {ui.RoleText, column.value}} {
			info, found := tt.AccessByRole(want.role, want.name)
			bounds := info.Bounds
			if !found || info.Offscreen || bounds.Empty() || bounds.X < table.Bounds.X || bounds.Y < table.Bounds.Y ||
				bounds.X+bounds.W > table.Bounds.X+table.Bounds.W+0.1 || bounds.Y+bounds.H > table.Bounds.Y+table.Bounds.H+0.1 {
				t.Errorf("task column %q content %q is not visible inside the table: found=%v bounds=%+v table=%+v", column.title, want.name, found, bounds, table.Bounds)
			}
		}
	}
}
