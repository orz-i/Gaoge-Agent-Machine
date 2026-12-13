package workbench

import (
	"reflect"
	"testing"

	"github.com/egoist/mygo/ui"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

type workflowViewActions struct {
	terminalTestActions
	machines   []app.MachineCommand
	workspaces []string
	files      []app.FileCommand
	browse     []string
	taskCalls  []string
	argv, cwd  string
}

func (a *workflowViewActions) ManageMachine(cmd app.MachineCommand) error {
	a.machines = append(a.machines, cmd)
	return nil
}

func (a *workflowViewActions) ManageWorkspace(_ uint64, kind, id string) error {
	a.workspaces = append(a.workspaces, kind+":"+id)
	return nil
}

func (a *workflowViewActions) BrowseFiles(_ app.Target, p string) error {
	a.browse = append(a.browse, p)
	return nil
}

func (a *workflowViewActions) OperateFile(cmd app.FileCommand) error {
	a.files = append(a.files, cmd)
	return nil
}
func (a *workflowViewActions) CancelFiles() {}
func (a *workflowViewActions) SubmitTask(_ app.Target, argv, cwd string) (string, error) {
	if _, err := app.ParseTaskCommand(argv, cwd); err != nil {
		return "", err
	}
	a.argv, a.cwd = argv, cwd
	a.taskCalls = append(a.taskCalls, "submit")
	return "generated-id", nil
}

func (a *workflowViewActions) TrackTask(_ app.Target, id string) error {
	a.taskCalls = append(a.taskCalls, "track:"+id)
	return nil
}
func (a *workflowViewActions) SelectTask(string) {}
func (a *workflowViewActions) ManageTask(_ uint64, key, kind string) error {
	a.taskCalls = append(a.taskCalls, kind+":"+key)
	return nil
}
func (a *workflowViewActions) StopTaskOutput() {}

func workflowViewTester(t *testing.T) (*ui.Tester, *ui.Signal[app.Snapshot], *workflowViewActions) {
	t.Helper()
	state := ui.NewSignalFunc(app.Snapshot{
		Configured: true, ProfileGeneration: 1, SelectionGeneration: 2, SelectedMachine: "machine-exact",
		Machines:   []app.Machine{{ID: "machine-exact", Backend: "container", State: "running", Workspace: "workspace-exact", Terminal: true}},
		Workspaces: app.WorkspacesState{Loaded: true, Items: []v1.Workspace{{ID: "workspace-exact"}, {ID: "local"}}},
		Files:      app.FilesState{MachineID: "machine-exact", Path: ".", Loaded: true, Entries: []v1.Entry{{Name: "src", Directory: true}}},
	}, nil)
	actions := &workflowViewActions{}
	tt := ui.NewTester(func() { render(state, actions) }, 1400, 1100)
	t.Cleanup(tt.Close)
	return tt, state, actions
}

func viewClick(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	if err := tt.Click(label); err != nil {
		t.Fatal(err)
	}
}

func viewFill(t *testing.T, tt *ui.Tester, label, text string) {
	t.Helper()
	if err := tt.Focus(label); err != nil {
		t.Fatal(err)
	}
	tt.Key(ui.Ctrl, ui.KeyA)
	tt.Type(text)
}

func TestWorkflowViewsNavigateWorkspaceConfirmAndLifecycleForms(t *testing.T) {
	tt, state, a := workflowViewTester(t)
	viewClick(t, tt, "工作区")
	if !tt.HasText("工作区管理") || !tt.HasText("API 仅返回工作区 ID") {
		t.Fatalf("workspace view=%q", tt.Texts())
	}
	viewClick(t, tt, "刷新工作区")
	viewClick(t, tt, "创建工作区")
	viewClick(t, tt, "workspace-exact")
	viewClick(t, tt, "删除工作区…")
	if !tt.HasText("目标工作区 ID：workspace-exact") || !tt.HasText("工作区卷及全部数据") || !tt.HasText("容器挂载的工作区数据") || len(a.workspaces) != 2 {
		t.Fatal("workspace removal lacked exact confirmation")
	}
	tt.Key(0, ui.KeyEnter) // destructive action is not the default
	if len(a.workspaces) != 2 {
		t.Fatal("Enter accepted destructive default")
	}
	viewClick(t, tt, "删除工作区…")
	viewClick(t, tt, "确认执行")
	if !reflect.DeepEqual(a.workspaces, []string{"list:", "create:", "remove:workspace-exact"}) {
		t.Fatalf("workspace actions=%v", a.workspaces)
	}
	viewClick(t, tt, "环境")
	viewClick(t, tt, "创建机器…")
	viewFill(t, tt, "机器镜像", "allowed:image")
	viewFill(t, tt, "机器工作区 ID", "workspace-exact")
	viewFill(t, tt, "机器资源 JSON", `{"memory":268435456,"network_mode":"none"}`)
	viewClick(t, tt, "提交创建")
	if len(a.machines) != 1 || a.machines[0].Create.Memory != 268435456 || a.machines[0].Create.Workspace != "workspace-exact" {
		t.Fatalf("create=%+v", a.machines)
	}
	viewClick(t, tt, "移除机器…")
	if !tt.HasText("移除机器 machine-exact") || !tt.HasText("工作区 workspace-exact 将保留") {
		t.Fatal("machine impact copy missing")
	}
	next := state.Peek()
	next.SelectionGeneration++
	state.Set(next)
	tt.Frame()
	if tt.HasText("确认执行") {
		t.Fatal("confirmation survived selection generation change")
	}
	if len(a.machines) != 1 {
		t.Fatal("stale confirmation dispatched")
	}
	viewClick(t, tt, "移除机器…")
	viewClick(t, tt, "确认执行")
	if len(a.machines) != 2 || a.machines[1].Target.MachineID != "machine-exact" || a.machines[1].Kind != "remove" {
		t.Fatal("incorrect lifecycle target")
	}
}

func TestWorkflowFileViewNavigationSearchPatchAndTransfers(t *testing.T) {
	tt, state, a := workflowViewTester(t)
	viewClick(t, tt, "文件")
	viewFill(t, tt, "目录路径", "src")
	viewClick(t, tt, "浏览目录")
	if !reflect.DeepEqual(a.browse, []string{"src"}) {
		t.Fatal(a.browse)
	}
	next := state.Peek()
	next.Files.Path = "src"
	next.Files.Entries = []v1.Entry{{Name: "a.txt", Mode: "-rw-------"}}
	state.Set(next)
	tt.Frame()
	viewClick(t, tt, "a.txt")
	viewClick(t, tt, "删除文件/空目录…")
	if !tt.HasText("machine-exact") || !tt.HasText("工作区相对路径：src/a.txt") || len(a.files) != 0 {
		t.Fatal("file delete missing confirmation")
	}
	viewClick(t, tt, "确认执行")
	if len(a.files) != 1 || a.files[0].Path != "src/a.txt" {
		t.Fatal(a.files)
	}
	viewFill(t, tt, "本机文件路径", `C:\exports\a.txt`)
	viewClick(t, tt, "上传…")
	viewClick(t, tt, "确认执行")
	viewClick(t, tt, "下载…")
	viewClick(t, tt, "确认执行")
	if len(a.files) != 3 || a.files[1].Kind != "upload" || a.files[2].Kind != "download" {
		t.Fatal(a.files)
	}
	viewClick(t, tt, "搜索文本")
	viewFill(t, tt, "搜索内容", "needle")
	viewFill(t, tt, "搜索 glob", "*.go")
	viewClick(t, tt, "搜索")
	if len(a.files) != 4 || a.files[3].Path != "src" || a.files[3].Search.Query != "needle" {
		t.Fatalf("search=%+v", a.files)
	}
	viewClick(t, tt, "精确补丁")
	viewFill(t, tt, "补丁原文", "old")
	viewFill(t, tt, "补丁新文", "new")
	viewClick(t, tt, "替换所有匹配")
	viewClick(t, tt, "应用补丁…")
	if len(a.files) != 4 || !tt.HasText("工作区相对路径：src/a.txt") || !tt.HasText("替换所有匹配") {
		t.Fatal("patch dispatched before confirmation")
	}
	viewClick(t, tt, "确认执行")
	if len(a.files) != 5 || a.files[4].Patch.OldText != "old" || !a.files[4].Patch.ReplaceAll {
		t.Fatalf("patch=%+v", a.files)
	}
}

func TestWorkflowTaskViewFormsUnknownCancellationAndExit(t *testing.T) {
	tt, state, a := workflowViewTester(t)
	viewClick(t, tt, "任务")
	if !tt.HasText("不是完整服务端历史") || !tt.HasText("无法自动恢复历史") {
		t.Fatal("task history scope missing")
	}
	viewFill(t, tt, "任务 JSON argv", "echo unsafe")
	viewClick(t, tt, "提交新任务")
	if len(a.taskCalls) != 0 || !tt.HasText("argv 须为非空 JSON 字符串数组") {
		t.Fatal("invalid argv dispatched")
	}
	viewFill(t, tt, "任务 JSON argv", `["program","a b"]`)
	viewFill(t, tt, "任务 cwd", "src")
	viewClick(t, tt, "提交新任务")
	if a.argv != `["program","a b"]` || a.cwd != "src" {
		t.Fatal("argv form changed argument boundaries")
	}
	viewFill(t, tt, "已知任务 ID", "known-id")
	viewClick(t, tt, "按 ID 查询")
	if !reflect.DeepEqual(a.taskCalls, []string{"submit", "track:known-id"}) {
		t.Fatal(a.taskCalls)
	}
	next := state.Peek()
	next.Tasks = []app.Task{{ID: "known-id", MachineID: "machine-exact", Unconfirmed: true, Receipt: v1.OperationReceipt{State: v1.OperationUnknown}}}
	next.SelectedTask = next.Tasks[0].Key()
	state.Set(next)
	tt.Frame()
	if !tt.HasText("未知 · 结果未确认") {
		t.Fatal("unknown result hidden")
	}
	viewClick(t, tt, "取消任务…")
	if !tt.HasText("任务 ID：known-id") || len(a.taskCalls) != 2 {
		t.Fatal("cancel missing exact confirmation")
	}
	viewClick(t, tt, "确认执行")
	if a.taskCalls[2] != "cancel:machine-exact/known-id" {
		t.Fatal(a.taskCalls)
	}
	viewClick(t, tt, "取消任务…")
	next = state.Peek()
	next.Tasks = append(next.Tasks, app.Task{ID: "other-task", MachineID: "machine-exact"})
	next.SelectedTask = next.Tasks[1].Key()
	state.Set(next)
	tt.Frame()
	if tt.HasText("确认执行") || len(a.taskCalls) != 3 {
		t.Fatal("task confirmation survived a task selection change")
	}
	next = state.Peek()
	next.SelectedTask = next.Tasks[0].Key()
	state.Set(next)
	tt.Frame()
	next = state.Peek()
	next.Tasks[0].CancelPending = true
	state.Set(next)
	tt.Frame()
	if !tt.HasText("正在取消 · 结果未确认") {
		t.Fatal("cancelling state hidden")
	}
	next = state.Peek()
	n := 37
	next.Tasks[0].Receipt = v1.OperationReceipt{State: v1.OperationFailed, ExitCode: &n}
	next.Tasks[0].Unconfirmed = false
	next.Tasks[0].CancelPending = false
	state.Set(next)
	tt.Frame()
	if !tt.HasText("原始退出码：37") {
		t.Fatal("nonzero exit result hidden")
	}
}
