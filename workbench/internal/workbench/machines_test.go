package workbench

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestMachineSearchProtectsHiddenSelectionAndPendingTarget(t *testing.T) {
	m := monitorSnapshot()
	tt, state, a := monitorTester(t, m)
	tt.Key(ui.Cmd, ui.KeyF)
	if !tt.Focused("搜索机器") {
		t.Fatal("find shortcut did not focus the search field")
	}
	tt.Type("  WoRKSpace-1   ALPINE  已停止  build-01")
	if !tt.HasText("显示 1 / 12 台") || !tt.HasText("已选机器被筛选隐藏") || !tt.HasText("build-01") || len(a.selections) != 0 {
		t.Fatalf("filtered view = %q; selected = %v", tt.Texts(), a.selections)
	}
	checkDisabled(t, tt, "停止", true)
	checkDisabled(t, tt, "移除机器…", true)
	viewClick(t, tt, "终端")
	checkDisabled(t, tt, "打开终端", true)
	m.Terminal.MachineID, m.Terminal.Opening = m.SelectedMachine, true
	state.Set(m)
	tt.Frame()
	checkDisabled(t, tt, "关闭终端", true)
	clickMachineFileTab(t, tt)
	checkDisabled(t, tt, "浏览目录", true)
	viewClick(t, tt, "运行中")
	if !tt.HasText("没有匹配的机器") || !tt.HasText("清空筛选") {
		t.Fatalf("no results = %q", tt.Texts())
	}
	viewClick(t, tt, "清空筛选")
	checkDisabled(t, tt, "停止", false)
	checkDisabled(t, tt, "浏览目录", false)
	viewClick(t, tt, "终端")
	checkDisabled(t, tt, "关闭终端", false)
	if tt.HasText("已选机器被筛选隐藏") || len(a.selections) != 0 || a.closed != 0 {
		t.Fatal("filtering changed the selected terminal or file target")
	}
	viewClick(t, tt, "已停止")
	viewClick(t, tt, "build-01")
	if !slices.Equal(a.selections, []string{"build-01"}) {
		t.Fatalf("selection commands = %v", a.selections)
	}
	checkDisabled(t, tt, "移除机器…", true)
	m.SelectedMachine = "build-01"
	m.Terminal.MachineID, m.Terminal.Opening = "", false
	m.SelectionGeneration++
	state.Set(m)
	tt.Frame()
	checkDisabled(t, tt, "启动", false)
	viewClick(t, tt, "启动")
	if len(a.machines) != 1 || a.machines[0].Target != m.Target() {
		t.Fatalf("start target = %+v", a.machines)
	}
}

func checkDisabled(t *testing.T, tt *ui.Tester, name string, disabled bool) {
	t.Helper()
	if item, found := tt.AccessByRole(ui.RoleButton, name); !found || item.Disabled != disabled {
		t.Fatalf("button %q disabled=%v, want %v; found=%v", name, item.Disabled, disabled, found)
	}
}

func clickMachineFileTab(t *testing.T, tt *ui.Tester) {
	t.Helper()
	tab, found := tt.AccessByRole(ui.RoleTab, "文件")
	if !found || tab.Offscreen || tab.Bounds.Empty() {
		t.Fatal("missing file tab")
	}
	tt.ClickAt(tab.Bounds.Center())
}

func TestMachineFiltersAndSelectionResetOnProfileChange(t *testing.T) {
	m := monitorSnapshot()
	tt, state, a := monitorTester(t, m)
	viewFill(t, tt, "搜索机器", "unmatched")
	tt.Key(0, ui.KeyEscape)
	if !tt.HasText("build-00") || tt.HasText("没有匹配的机器") {
		t.Fatal("Escape did not clear the search")
	}
	viewFill(t, tt, "搜索机器", "build-00")
	viewClick(t, tt, "运行中")
	viewClick(t, tt, "终端")
	viewClick(t, tt, "展开面板")
	viewClick(t, tt, "打开终端")
	if a.opened != 1 {
		t.Fatalf("terminal opened %d times", a.opened)
	}
	m.ProfileGeneration++
	m.SelectedMachine = ""
	state.Set(m)
	tt.Frame()
	if !tt.HasText("尚未选择机器") || tt.HasText("清空筛选") || !tt.HasText("build-01") || len(a.selections) != 0 {
		t.Fatalf("new endpoint retained the previous selection or filters: %q", tt.Texts())
	}
	checkDisabled(t, tt, "停止", true)
	viewClick(t, tt, "build-00")
	tt.Key(0, ui.KeyDown)
	if !slices.Equal(a.selections, []string{"build-00", "build-01"}) {
		t.Fatalf("pointer and arrow key selection = %v", a.selections)
	}
}

func TestMachineFilterRechecksStatusWhileConfirming(t *testing.T) {
	m := monitorSnapshot()
	tt, state, a := monitorTester(t, m)
	viewClick(t, tt, "运行中")
	viewClick(t, tt, "停止")
	if !tt.HasText("确认执行") {
		t.Fatal("missing stop confirmation")
	}
	m.Machines = slices.Clone(m.Machines)
	m.Machines[0].State = "stopped"
	state.Set(m)
	tt.Frame()
	if tt.HasText("确认执行") || !tt.HasText("已选机器被筛选隐藏") || len(a.machines) != 0 {
		t.Fatalf("stale confirmation = %q", tt.Texts())
	}
}

func TestMachineConfirmationExpiresOnListFailure(t *testing.T) {
	for _, label := range []string{"移除机器…", "停止"} {
		t.Run(label, func(t *testing.T) {
			m := monitorSnapshot()
			tt, state, a := monitorTester(t, m)
			viewClick(t, tt, label)
			confirm, found := tt.Find("确认执行")
			if !found {
				t.Fatal("missing machine confirmation")
			}
			failed := m
			failed.MachineError = "临时读取失败"
			if label == "移除机器…" {
				failed.Machines = nil // Also reject cached rows if an error accompanies them.
			}
			state.Set(failed)
			tt.Frame()
			if tt.HasText("确认执行") || !tt.HasText("临时读取失败") {
				t.Fatal("machine confirmation survived a failed list refresh")
			}
			checkDisabled(t, tt, label, true)
			tt.ClickAt(confirm.Center())
			state.Set(m)
			tt.Frame()
			if tt.HasText("确认执行") || len(a.machines) != 0 || len(a.selections) != 0 || a.closed != 0 {
				t.Fatal("recovery revived the operation or changed the selection or terminal")
			}
			viewClick(t, tt, label)
			viewClick(t, tt, "确认执行")
			if len(a.machines) != 1 || a.machines[0].Target != m.Target() {
				t.Fatalf("fresh confirmation = %+v", a.machines)
			}
		})
	}
}

func TestMachineListFailureKeepsWorkspaceConfirmation(t *testing.T) {
	tt, state, a := workflowViewTester(t)
	viewClick(t, tt, "工作区")
	viewClick(t, tt, "workspace-exact")
	viewClick(t, tt, "删除工作区…")
	m := state.Peek()
	m.MachineError, m.Machines = "临时读取失败", nil
	state.Set(m)
	tt.Frame()
	viewClick(t, tt, "确认执行")
	if !slices.Equal(a.workspaces, []string{"remove:workspace-exact"}) {
		t.Fatalf("workspace confirmation changed after machine list failure: %v", a.workspaces)
	}
}

func TestMachineRejectedRowResyncsSelection(t *testing.T) {
	m := monitorSnapshot()
	tt, state, a := monitorTester(t, m)
	// The controller already dropped build-01 and ignores the click. Its
	// queued list update is the only snapshot, with the original target.
	m.Machines = slices.Delete(slices.Clone(m.Machines), 1, 2)
	viewClick(t, tt, "build-01")
	checkDisabled(t, tt, "移除机器…", true)
	state.Set(m)
	tt.Frame()
	if !tt.HasText("机器：build-00") || !slices.Equal(a.selections, []string{"build-01"}) || a.closed != 0 {
		t.Fatalf("rejected selection = %v, view = %q", a.selections, tt.Texts())
	}
	checkDisabled(t, tt, "停止", false)
	viewClick(t, tt, "build-02")
	m.Refreshing = true
	state.Set(m)
	tt.Frame()
	checkDisabled(t, tt, "停止", true)
	m.SelectedMachine = "build-02"
	m.SelectionGeneration++
	state.Set(m)
	tt.Frame()
	viewClick(t, tt, "停止")
	viewClick(t, tt, "确认执行")
	if len(a.machines) != 1 || a.machines[0].Target != m.Target() || !slices.Equal(a.selections, []string{"build-01", "build-02"}) {
		t.Fatalf("selection = %v, stop = %+v", a.selections, a.machines)
	}
}

func TestMachineRejectedRowWhileAway(t *testing.T) {
	m := monitorSnapshot()
	tt, state, a := monitorTester(t, m)
	viewClick(t, tt, "build-01")
	viewClick(t, tt, "监控")
	removed := m
	removed.Machines = slices.Delete(slices.Clone(m.Machines), 1, 2)
	state.Set(removed)
	tt.Frame()
	state.Set(m) // The same ID can be reused before the user returns.
	tt.Frame()
	viewClick(t, tt, "去环境")
	checkDisabled(t, tt, "停止", false)
	if !tt.HasText("机器：build-00") || !slices.Equal(a.selections, []string{"build-01"}) {
		t.Fatal("returning to the machine list restored a rejected selection")
	}
}

func TestMachineFilterClosesCreateOnlyWhenRowIsHidden(t *testing.T) {
	m := monitorSnapshot()
	tt, state, a := monitorTester(t, m)
	viewClick(t, tt, "运行中")
	viewClick(t, tt, "创建机器…")
	fillMachineInput(t, tt, "机器镜像", "allowed:image")
	fillMachineInput(t, tt, "机器工作区 ID", "workspace")
	failed := m
	failed.MachineError, failed.Machines = "临时读取失败", nil
	state.Set(failed)
	tt.Frame()
	checkDisabled(t, tt, "提交创建", true)
	state.Set(m)
	tt.Frame()
	if machineFieldValue(t, tt, "机器镜像") != "allowed:image" || machineFieldValue(t, tt, "机器工作区 ID") != "workspace" {
		t.Fatal("a failed poll discarded the create draft")
	}
	checkDisabled(t, tt, "提交创建", false)
	m.Machines = slices.Clone(m.Machines)
	m.Machines[0].State = "stopped"
	state.Set(m)
	tt.Frame()
	if tt.HasText("提交创建") || !tt.HasText("已选机器被筛选隐藏") || len(a.machines) != 0 {
		t.Fatal("status filter did not dismiss the create draft without submitting it")
	}
	checkDisabled(t, tt, "创建机器…", true)
}

func TestMachineFilePanelPreservesDraftAndTarget(t *testing.T) {
	m := monitorSnapshot()
	tt, state, a := monitorTester(t, m)
	clickMachineFileTab(t, tt)
	viewFill(t, tt, "目录路径", "docs/subdir")
	viewClick(t, tt, "展开面板")
	failed := m
	failed.MachineError, failed.Machines = "临时读取失败", nil
	state.Set(failed)
	tt.Frame()
	checkDisabled(t, tt, "浏览目录", true)
	state.Set(m)
	tt.Frame()
	viewClick(t, tt, "显示机器列表")
	viewClick(t, tt, "浏览目录")
	if !slices.Equal(a.browse, []string{"docs/subdir"}) || len(a.selections) > 0 {
		t.Fatalf("expanding files changed draft or selection: browse=%v selection=%v", a.browse, a.selections)
	}
}

func TestMachineCreatedStatusFilterAndCounts(t *testing.T) {
	m := monitorSnapshot()
	m.Machines = m.Machines[:3]
	m.Machines[2].State = "created"
	m.Monitor.Samples[29].MachineCount, m.Monitor.Samples[29].RunningCount = 3, 1
	tt, _, _ := monitorTester(t, m)
	for _, query := range []string{"已创建", "CREATED"} {
		viewFill(t, tt, "搜索机器", query)
		if !tt.HasText("显示 1 / 3 台") || !tt.HasText("build-02") {
			t.Fatalf("query %q = %q", query, tt.Texts())
		}
	}
	viewClick(t, tt, "已停止")
	if !tt.HasText("没有匹配的机器") {
		t.Fatal("created machine was classified as stopped")
	}
	viewClick(t, tt, "清空筛选")
	viewClick(t, tt, "已创建")
	if !tt.HasText("显示 1 / 3 台") || !tt.HasText("build-02") {
		t.Fatalf("created filter = %q", tt.Texts())
	}
	viewClick(t, tt, "监控")
	if !tt.HasText("3 台机器 · 1 台运行中") || !tt.HasText("1 / 3") {
		t.Fatalf("created machine was miscounted: %q", tt.Texts())
	}
}

func TestWorkbenchNativePanelsAtSupportedSizes(t *testing.T) {
	for _, scale := range []float32{1, 1.25, 1.5, 2} {
		t.Run(fmt.Sprintf("scale-%g", scale), func(t *testing.T) {
			m := monitorSnapshot()
			m.Profile.Endpoint += strings.Repeat("long-address", 120)
			m.Status.LocalAddress = strings.Repeat("host", 80)
			m.Machines[0].Workspace = strings.Repeat("工作区", 120)
			m.Machines[0].Image = strings.Repeat("long-image", 48)
			tt, _, _ := monitorTester(t, m)
			tt.SetScale(scale)
			tt.SetDark(scale > 1.25)
			for _, size := range [][2]float32{{1180, 780}, {900, 640}} {
				tt.Resize(size[0], size[1])
				checkNativeBounds(t, tt, size, "设置连接", "刷新", "断开", "机器列表", "机器详情", "检查时间：12-15 15:08:30")
				checkColumnHeaders(t, tt, "机器列表", "机器", "后端", "状态", "工作区", "镜像")
				if table, _ := tt.AccessNamed("机器列表"); table.Bounds.H < 32*6 {
					t.Fatalf("list cannot fit header and five machines: %+v", table.Bounds)
				}
				viewClick(t, tt, "终端")
				checkNativeBounds(t, tt, size, "打开终端", "关闭终端", "机器列表")
				viewClick(t, tt, "展开面板")
				if panel, found := tt.AccessByRole(ui.RoleTabPanel, ""); !found || panel.Bounds.H < size[1]-165 {
					t.Fatalf("expanded terminal bounds = %+v", panel.Bounds)
				}
				clickMachineFileTab(t, tt)
				checkNativeBounds(t, tt, size, "目录路径", "浏览目录", "展开面板")
				viewClick(t, tt, "机器详情")
				viewClick(t, tt, "监控")
				checkNativeBounds(t, tt, size, "监控总览", "刷新耗时", "刷新历史列表", "去环境", "检查时间：12-15 15:08:30")
				checkColumnHeaders(t, tt, "刷新历史列表", "检查时间", "耗时", "服务", "本地 API", "隧道", "运行 / 总数", "请求结果")
				if table, _ := tt.AccessNamed("刷新历史列表"); table.Bounds.H < size[1]-500 {
					t.Fatalf("history failed to grow with the window: %+v", table.Bounds)
				}
				viewClick(t, tt, "去环境")
			}
		})
	}
}

func checkNativeBounds(t *testing.T, tt *ui.Tester, size [2]float32, labels ...string) {
	t.Helper()
	for _, name := range labels {
		bounds, found := tt.Find(name)
		if !found || bounds.Empty() || bounds.X < 0 || bounds.Y < 0 || bounds.X+bounds.W > size[0]+0.1 || bounds.Y+bounds.H > size[1]+0.1 {
			t.Errorf("%q at %+v is outside %v (found=%v)", name, bounds, size, found)
		}
	}
}

func checkColumnHeaders(t *testing.T, tt *ui.Tester, table string, headers ...string) {
	t.Helper()
	area, found := tt.AccessNamed(table)
	if !found || area.Offscreen || area.Bounds.Empty() {
		t.Fatalf("missing table %q", table)
	}
	for _, title := range headers {
		cell, found := tt.AccessByRole(ui.RoleColumnHeader, title)
		b := cell.Bounds
		if !found || cell.Offscreen || b.Empty() || b.X < area.Bounds.X || b.X+b.W > area.Bounds.X+area.Bounds.W+0.1 {
			t.Errorf("%q header %q at %+v not visible inside %+v", table, title, b, area.Bounds)
		}
	}
}
