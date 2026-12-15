package workbench

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

func fillMachineInput(t *testing.T, tt *ui.Tester, name, text string) {
	t.Helper()
	viewClick(t, tt, name)
	if !tt.Focused(name) {
		t.Fatalf("click did not reach %q", name)
	}
	tt.Key(ui.Cmd, ui.KeyA)
	if text == "" {
		tt.Key(0, ui.KeyBackspace)
	} else {
		tt.Type(text)
	}
}

func machineFieldValue(t *testing.T, tt *ui.Tester, name string) string {
	t.Helper()
	info, found := tt.AccessByRole(ui.RoleTextField, name)
	if !found || info.Offscreen || info.Bounds.Empty() {
		t.Fatalf("missing field %q", name)
	}
	return info.Value
}

func TestMachineConfigNativeFormSubmitAndCancel(t *testing.T) {
	tt, state, a := workflowViewTester(t)
	workspace := "gam-workspace-" + strings.Repeat("1234abcd", 8)
	model := state.Peek()
	model.Workspaces.Items = []v1.Workspace{{ID: "local"}, {ID: workspace}}
	state.Set(model)
	tt.Frame()
	viewClick(t, tt, "终端")
	for _, size := range [][2]float32{{900, 640}, {1180, 780}} {
		tt.Resize(size[0], size[1])
		before, ok := tt.Find("打开终端")
		if !ok {
			t.Fatal("terminal control missing")
		}
		viewClick(t, tt, "创建机器…")
		if after, ok := tt.Find("打开终端"); !ok || after != before {
			t.Fatalf("terminal moved at %v: %v -> %v", size, before, after)
		}
		fillMachineInput(t, tt, "机器镜像", "allowed:image")
		viewClick(t, tt, "选择工作区")
		if _, ok := tt.AccessByRole(ui.RoleMenuItem, "local"); ok {
			t.Fatal("local is not a container workspace")
		}
		viewClick(t, tt, workspace)
		if got := machineFieldValue(t, tt, "机器工作区 ID"); got != workspace {
			t.Fatalf("workspace menu filled %q", got)
		}
		fillMachineInput(t, tt, "机器CPU（核）", "1.250000001")
		fillMachineInput(t, tt, "机器内存（MiB）", "256")
		fillMachineInput(t, tt, "机器进程上限", "128")
		viewClick(t, tt, "bridge")
		fillMachineInput(t, tt, "机器tmpfs（MiB）", "12.5")
		fillMachineInput(t, tt, "机器shm（MiB）", "16")
		tt.Key(0, ui.KeyEnter)
		if len(a.machines) != 0 || len(a.workspaces) != 0 {
			t.Fatal("editing or choosing a workspace dispatched an action")
		}
		want := v1.CreateMachine{Image: "allowed:image", Workspace: workspace, NanoCPUs: 1_250_000_001, Memory: 256 << 20, PidsLimit: 128, NetworkMode: "bridge", TmpfsSize: 13_107_200, ShmSize: 16 << 20}
		raw := machineFieldValue(t, tt, "机器资源 JSON")
		if cfg, err := app.ParseMachineConfig(want.Image, want.Workspace, raw); err != nil || cfg != want {
			t.Fatalf("preview %q = %+v / %v", raw, cfg, err)
		}
		btn, ok := tt.Find("提交创建")
		if !ok {
			t.Fatal("submit button missing")
		}
		viewClick(t, tt, "提交创建")
		tt.ClickAt(btn.Center())
		if len(a.machines) != 1 || a.machines[0] != (app.MachineCommand{Target: state.Peek().Target(), Kind: "create", Create: want}) {
			t.Fatalf("create at %v = %+v", size, a.machines)
		}
		a.machines = nil
		viewClick(t, tt, "创建机器…")
		fillMachineInput(t, tt, "机器镜像", "cancel-me")
		fillMachineInput(t, tt, "机器工作区 ID", "manual-id")
		fillMachineInput(t, tt, "机器资源 JSON", `{"network_mode":"none"}`)
		viewClick(t, tt, "取消")
		viewClick(t, tt, "创建机器…")
		if machineFieldValue(t, tt, "机器镜像") != "" || machineFieldValue(t, tt, "机器工作区 ID") != "" || machineFieldValue(t, tt, "机器资源 JSON") != "{}" {
			t.Fatal("reopened cancelled draft")
		}
		tt.Key(0, ui.KeyEscape)
		if len(a.machines) != 0 || tt.HasText("提交创建") {
			t.Fatal("cancel submitted the draft or left the form open")
		}
	}
}

func TestMachineConfigNativeEditErrorsAndDefaults(t *testing.T) {
	tt, _, a := workflowViewTester(t)
	tt.Resize(900, 640)
	viewClick(t, tt, "创建机器…")
	viewClick(t, tt, "提交创建")
	if !tt.HasText("请输入服务端允许的镜像") || len(a.machines) != 0 {
		t.Fatal("missing image/workspace did not stop submission in dialog")
	}
	fillMachineInput(t, tt, "机器镜像", "allowed:image")
	fillMachineInput(t, tt, "机器工作区 ID", "manual-workspace")
	const raw = `{"nano_cpus":500000001,"memory":268435457,"pids_limit":50,"network_mode":"none","tmpfs_size":4097}`
	fillMachineInput(t, tt, "机器资源 JSON", raw)
	if machineFieldValue(t, tt, "机器CPU（核）") != "0.500000001" || machineFieldValue(t, tt, "机器内存（MiB）") != "256.00000095367431640625" {
		t.Fatal("lost precision syncing from JSON")
	}
	fillMachineInput(t, tt, "机器进程上限", "1.1")
	assertCreateBlocked(t, tt, a, "表单未同步")
	if machineFieldValue(t, tt, "机器资源 JSON") != raw {
		t.Fatal("invalid form overwrote edited JSON")
	}
	fillMachineInput(t, tt, "机器进程上限", "")
	got, err := app.ParseMachineConfig("image", "ws", machineFieldValue(t, tt, "机器资源 JSON"))
	if err != nil || got.Memory != 268435457 || got.TmpfsSize != 4097 || got.NetworkMode != "none" || got.PidsLimit != 0 {
		t.Fatalf("clearing pids affected other fields: %+v / %v", got, err)
	}
	fillMachineInput(t, tt, "机器资源 JSON", `{"workspace":"override"}`)
	assertCreateBlocked(t, tt, a, "JSON 未同步")
	choice, found := tt.AccessByRole(ui.RoleRadio, "bridge")
	if !found || !choice.Disabled {
		t.Fatal("form can overwrite invalid JSON")
	}
	tt.ClickAt(choice.Bounds.Center())
	if machineFieldValue(t, tt, "机器资源 JSON") != `{"workspace":"override"}` {
		t.Fatal("network change overwrote invalid JSON")
	}
	fillMachineInput(t, tt, "机器资源 JSON", "")
	if machineFieldValue(t, tt, "机器内存（MiB）") != "" {
		t.Fatal("clearing JSON retained stale memory")
	}
	viewClick(t, tt, "none")
	if machineFieldValue(t, tt, "机器资源 JSON") != `{"network_mode":"none"}` {
		t.Fatal("explicit none did not override the network default")
	}
	viewClick(t, tt, "默认")
	if machineFieldValue(t, tt, "机器资源 JSON") != "{}" {
		t.Fatal("default network retained explicit mode")
	}
	fillMachineInput(t, tt, "机器内存（MiB）", "5")
	assertCreateBlocked(t, tt, a, "内存至少为 6 MiB")
	viewClick(t, tt, "重置资源")
	if machineFieldValue(t, tt, "机器资源 JSON") != "{}" || machineFieldValue(t, tt, "机器内存（MiB）") != "" {
		t.Fatal("reset did not clear both editors")
	}
	fillMachineInput(t, tt, "机器内存（MiB）", "0")
	viewClick(t, tt, "提交创建")
	if len(a.machines) != 1 || a.machines[0].Create != (v1.CreateMachine{Image: "allowed:image", Workspace: "manual-workspace"}) {
		t.Fatalf("server defaults = %+v", a.machines)
	}
}

func assertCreateBlocked(t *testing.T, tt *ui.Tester, a *workflowViewActions, reason string) {
	t.Helper()
	button, ok := tt.AccessByRole(ui.RoleButton, "提交创建")
	if !ok || !button.Disabled || !tt.HasText(reason) {
		t.Fatalf("submit not blocked for %q: %q", reason, tt.Texts())
	}
	tt.ClickAt(button.Bounds.Center())
	if len(a.machines) != 0 {
		t.Fatalf("invalid draft dispatched: %+v", a.machines)
	}
}

func TestMachineConfigNativeTargetAndCapability(t *testing.T) {
	tt, state, a := workflowViewTester(t)
	tt.Resize(900, 640)
	viewClick(t, tt, "创建机器…")
	fillMachineInput(t, tt, "机器镜像", "allowed:image")
	fillMachineInput(t, tt, "机器工作区 ID", "manual-id")
	model := state.Peek()
	model.MachineAction.Busy = true
	state.Set(model)
	tt.Frame()
	assertCreateBlocked(t, tt, a, "机器操作进行中")
	model.MachineAction.Busy = false
	model.MachineError = "failed"
	model.Workspaces.Action.Error = "failed"
	state.Set(model)
	tt.Frame()
	assertCreateBlocked(t, tt, a, "容器后端能力尚未确定")
	model.MachineError, model.Workspaces.Action.Error = "", ""
	model.SelectionGeneration++
	state.Set(model)
	tt.Frame()
	if tt.HasText("提交创建") {
		t.Fatal("selection generation did not expire create form")
	}
	viewClick(t, tt, "创建机器…")
	if machineFieldValue(t, tt, "机器镜像") != "" {
		t.Fatal("old image survived selection change")
	}
	model.ProfileGeneration++
	state.Set(model)
	tt.Frame()
	if tt.HasText("提交创建") || len(a.machines) != 0 {
		t.Fatal("profile generation did not invalidate create form")
	}
}

func TestMachineConfigStartCreatedAndStopped(t *testing.T) {
	tt, state, a := workflowViewTester(t)
	tt.Resize(900, 640)
	for _, status := range []string{"created", "running", "stopped", "unknown"} {
		model := state.Peek()
		machine := model.Machines[0]
		machine.State = status
		model.Machines = []app.Machine{machine}
		state.Set(model)
		tt.Frame()
		start, ok := tt.AccessByRole(ui.RoleButton, "启动")
		allowed := status == "created" || status == "stopped"
		if !ok || start.Offscreen || start.Disabled == allowed {
			t.Fatalf("start button state for %q: %+v", status, start)
		}
		tt.ClickAt(start.Bounds.Center())
		if allowed {
			if len(a.machines) != 1 || a.machines[0] != (app.MachineCommand{Target: model.Target(), Kind: "start"}) {
				t.Fatalf("start from %q = %+v", status, a.machines)
			}
		} else if len(a.machines) != 0 {
			t.Fatalf("started %q", status)
		}
		a.machines = nil
	}
}

func TestMachineConfigBlockedWhileEditing(t *testing.T) {
	a := &workflowViewActions{}
	state := ui.NewSignalFunc(nativeRegressionSnapshot(), nil)
	blocked := ui.NewSignal(false)
	tt := ui.NewTester(func() {
		machineControls(newWorkflowUI(state, a), blocked.Get)
	}, 900, 640)
	defer tt.Close()
	viewClick(t, tt, "创建机器…")
	fillMachineInput(t, tt, "机器镜像", "allowed:image")
	fillMachineInput(t, tt, "机器工作区 ID", "workspace")
	blocked.Set(true)
	tt.Frame()
	if tt.HasText("提交创建") || len(a.machines) != 0 {
		t.Fatal("blocking a selection did not dismiss its form")
	}
	if button, ok := tt.AccessByRole(ui.RoleButton, "创建机器…"); !ok || !button.Disabled {
		t.Fatal("new draft possible while selection is blocked")
	}
}
