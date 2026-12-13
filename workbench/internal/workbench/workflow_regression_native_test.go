package workbench

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

type nativeRegressionActions struct {
	terminalTestActions
	workspaces []struct {
		profile  uint64
		kind, id string
	}
	files   []app.FileCommand
	browses []struct {
		target app.Target
		path   string
	}
	machines    []app.MachineCommand
	submissions []struct {
		target    app.Target
		argv, cwd string
	}
	taskActions []struct {
		profile   uint64
		key, kind string
	}
	stops int
}

func (f *nativeRegressionActions) ManageWorkspace(profile uint64, kind, id string) error {
	f.workspaces = append(f.workspaces, struct {
		profile  uint64
		kind, id string
	}{profile, kind, id})
	return nil
}

func (f *nativeRegressionActions) ManageMachine(cmd app.MachineCommand) error {
	f.machines = append(f.machines, cmd)
	return nil
}

func (f *nativeRegressionActions) BrowseFiles(target app.Target, name string) error {
	f.browses = append(f.browses, struct {
		target app.Target
		path   string
	}{target, name})
	return nil
}

func (f *nativeRegressionActions) OperateFile(cmd app.FileCommand) error {
	f.files = append(f.files, cmd)
	return nil
}
func (f *nativeRegressionActions) CancelFiles() {}
func (f *nativeRegressionActions) SubmitTask(target app.Target, argv, cwd string) (string, error) {
	f.submissions = append(f.submissions, struct {
		target    app.Target
		argv, cwd string
	}{target, argv, cwd})
	return "generated-once", nil
}
func (f *nativeRegressionActions) TrackTask(app.Target, string) error { return nil }
func (f *nativeRegressionActions) SelectTask(string)                  {}
func (f *nativeRegressionActions) ManageTask(profile uint64, key, kind string) error {
	f.taskActions = append(f.taskActions, struct {
		profile   uint64
		key, kind string
	}{profile, key, kind})
	return nil
}
func (f *nativeRegressionActions) StopTaskOutput() { f.stops++ }

func nativeRegressionSnapshot() app.Snapshot {
	return app.Snapshot{
		Configured: true, ProfileGeneration: 7, SelectionGeneration: 9, SelectedMachine: "m-<literal>&",
		Machines:   []app.Machine{{ID: "m-<literal>&", Backend: "container", State: "running", Workspace: "gam-workspace-native", Terminal: true}},
		Files:      app.FilesState{MachineID: "m-<literal>&", Path: "docs", Loaded: true, Entries: []v1.Entry{{Name: "a <b>#?%.txt", Size: 4}, {Name: "nested", Directory: true}}},
		Workspaces: app.WorkspacesState{Loaded: true, Items: []v1.Workspace{{ID: "local"}, {ID: "gam-workspace-native"}}},
	}
}

func nativeClick(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	if err := tt.Click(label); err != nil {
		t.Fatal(err)
	}
}

func nativeInput(t *testing.T, tt *ui.Tester, label, text string) {
	t.Helper()
	if err := tt.Focus(label); err != nil {
		t.Fatal(err)
	}
	tt.Key(ui.Ctrl, ui.KeyA)
	tt.Type(text)
}

func TestWorkflowRegressionNativeWorkspaceIntentsAndConfirmation(t *testing.T) {
	state := ui.NewSignalFunc(nativeRegressionSnapshot(), nil)
	actions := &nativeRegressionActions{}
	tt := ui.NewTester(func() {
		w := newWorkflowUI(state, actions)
		workspacesView(w)
		w.dialog()
	}, 1100, 760)
	defer tt.Close()
	nativeClick(t, tt, "刷新工作区")
	nativeClick(t, tt, "创建工作区")
	if len(actions.workspaces) != 2 || actions.workspaces[0].kind != "list" || actions.workspaces[1].kind != "create" {
		t.Fatalf("workspace intents = %+v", actions.workspaces)
	}
	nativeClick(t, tt, "gam-workspace-native")
	nativeClick(t, tt, "删除工作区…")
	if len(actions.workspaces) != 2 || !tt.HasText("gam-workspace-native") || !tt.HasText("无法撤销") {
		t.Fatalf("delete was not confirmed: %+v / %q", actions.workspaces, tt.Texts())
	}
	nativeClick(t, tt, "返回")
	if len(actions.workspaces) != 2 {
		t.Fatal("dismissal submitted a deletion")
	}
	nativeClick(t, tt, "删除工作区…")
	nativeClick(t, tt, "确认执行")
	if len(actions.workspaces) != 3 || actions.workspaces[2].kind != "remove" || actions.workspaces[2].id != "gam-workspace-native" || actions.workspaces[2].profile != 7 {
		t.Fatalf("delete target = %+v", actions.workspaces)
	}
}

func TestWorkflowRegressionNativeFilesLiteralPathsAndPatchIntent(t *testing.T) {
	state := ui.NewSignalFunc(nativeRegressionSnapshot(), nil)
	actions := &nativeRegressionActions{}
	tt := ui.NewTester(func() {
		w := newWorkflowUI(state, actions)
		filesView(w)
		w.dialog()
	}, 1240, 1300)
	defer tt.Close()
	if !tt.HasText("a <b>#?%.txt") || !tt.HasText("m-<literal>&") {
		t.Fatalf("literal identifiers = %q", tt.Texts())
	}
	nativeInput(t, tt, "目录路径", "src/文 #?%")
	nativeClick(t, tt, "浏览目录")
	if len(actions.browses) != 1 || actions.browses[0].path != "src/文 #?%" || actions.browses[0].target != state.Peek().Target() {
		t.Fatalf("browse = %+v", actions.browses)
	}
	nativeInput(t, tt, "文件目标路径", "docs/a <b>#?%.txt")
	nativeClick(t, tt, "删除文件/空目录…")
	if len(actions.files) != 0 || !tt.HasText("docs/a <b>#?%.txt") || !tt.HasText("目录须为空") {
		t.Fatalf("delete confirmation = %q", tt.Texts())
	}
	nativeClick(t, tt, "确认执行")
	if len(actions.files) != 1 || actions.files[0].Kind != "remove" || actions.files[0].Path != "docs/a <b>#?%.txt" {
		t.Fatalf("file delete = %+v", actions.files)
	}
	nativeClick(t, tt, "精确补丁")
	nativeInput(t, tt, "补丁原文", "old line")
	nativeInput(t, tt, "补丁新文", "new line")
	nativeClick(t, tt, "应用补丁…")
	if len(actions.files) != 1 || !tt.HasText("docs/a <b>#?%.txt") || !tt.HasText("无法通过桌面撤销") {
		t.Fatalf("patch confirmation = %q", tt.Texts())
	}
	nativeClick(t, tt, "确认执行")
	if len(actions.files) != 2 || actions.files[1].Kind != "patch" || actions.files[1].Patch.OldText != "old line" || actions.files[1].Patch.NewText != "new line" {
		t.Fatalf("patch intent = %+v", actions.files)
	}
}

func TestWorkflowRegressionNativeConfirmationExpiresOnSelection(t *testing.T) {
	state := ui.NewSignalFunc(nativeRegressionSnapshot(), nil)
	actions := &nativeRegressionActions{}
	var w *workflowUI
	tt := ui.NewTester(func() {
		w = newWorkflowUI(state, actions)
		machineControls(w)
		w.dialog()
	}, 1100, 700)
	defer tt.Close()
	nativeClick(t, tt, "移除机器…")
	if !tt.HasText("m-<literal>&") || !tt.HasText("gam-workspace-native") || !tt.HasText("将保留") {
		t.Fatalf("machine removal facts = %q", tt.Texts())
	}
	next := state.Peek()
	next.SelectionGeneration++
	next.SelectedMachine = "different"
	state.Set(next)
	tt.Frame()
	if w.open.Peek() || w.pending != nil || len(actions.machines) != 0 {
		t.Fatal("confirmation survived selection generation change")
	}
}

func TestWorkflowRegressionNativeTaskArgvAndObservedExit(t *testing.T) {
	snapshot := nativeRegressionSnapshot()
	code := 23
	task := app.Task{ID: "created-this-session", MachineID: snapshot.SelectedMachine, Receipt: v1.OperationReceipt{State: v1.OperationFailed, ExitCode: &code}, StdoutOffset: 5, StderrOffset: 3}
	snapshot.Tasks, snapshot.SelectedTask = []app.Task{task}, task.Key()
	state := ui.NewSignalFunc(snapshot, nil)
	actions := &nativeRegressionActions{}
	tt := ui.NewTester(func() {
		w := newWorkflowUI(state, actions)
		tasksView(w)
		w.dialog()
	}, 1240, 1400)
	defer tt.Close()
	if !tt.HasText("原始退出码：23") || !tt.HasText("stdout 5 / stderr 3") || !tt.HasText("不是完整服务端历史") {
		t.Fatalf("task observation = %q", tt.Texts())
	}
	nativeInput(t, tt, "任务 JSON argv", `["program","argument with spaces","#?%"]`)
	nativeInput(t, tt, "任务 cwd", "docs")
	nativeClick(t, tt, "提交新任务")
	if len(actions.submissions) != 1 || actions.submissions[0].cwd != "docs" || !strings.Contains(actions.submissions[0].argv, `"argument with spaces"`) || actions.submissions[0].target != snapshot.Target() {
		t.Fatalf("task submission = %+v", actions.submissions)
	}
	nativeClick(t, tt, "恢复输出")
	if len(actions.taskActions) != 1 || actions.taskActions[0].kind != "output" || actions.taskActions[0].key != task.Key() {
		t.Fatalf("output action = %+v", actions.taskActions)
	}
}
