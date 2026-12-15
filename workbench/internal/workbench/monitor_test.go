package workbench

import (
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

type monitorTestActions struct {
	workflowViewActions
	refreshes, discoveries int
	selections             []string
}

func (a *monitorTestActions) Refresh()                { a.refreshes++ }
func (a *monitorTestActions) RediscoverLocal()        { a.discoveries++ }
func (a *monitorTestActions) SelectMachine(id string) { a.selections = append(a.selections, id) }

func monitorSnapshot() app.Snapshot {
	checked := time.Date(2026, 12, 15, 15, 8, 30, 0, time.Local)
	m := app.InitialSnapshot()
	m.Configured, m.ProfileGeneration, m.MachinesAt = true, 7, checked
	m.Profile = app.ProfileInfo{Name: "本地 GAM", Endpoint: "http://127.0.0.1:18080"}
	m.Status = app.Status{
		Service: app.Running, LocalAPI: app.Connected, Tunnel: app.Disabled,
		PID: 8104, CheckedAt: checked, StartedAt: checked.Add(-time.Hour), UpdatedAt: checked.Add(-time.Second),
		LocalAddress: "127.0.0.1:18081",
	}
	m.Tasks = []app.Task{{ID: "example"}, {ID: "example2"}}
	for i := range 12 {
		machine := app.Machine{
			ID: fmt.Sprintf("build-%02d", i), Backend: "container", State: "running", Terminal: true,
			Workspace: fmt.Sprintf("workspace-%d", i), Image: "ubuntu:24.04", OS: "linux", Arch: "arm64", Shell: "bash",
		}
		if i%3 == 1 {
			machine.State, machine.Image = "stopped", "alpine:3.21"
		}
		m.Machines = append(m.Machines, machine)
	}
	m.SelectedMachine = m.Machines[0].ID
	for i := range 30 {
		sample := app.PollSample{
			At: checked.Add(time.Duration(i-29) * 5 * time.Second), Duration: time.Duration(18+i*i%67) * time.Millisecond,
			Service: m.Status.Service, LocalAPI: m.Status.LocalAPI, Tunnel: m.Status.Tunnel, MachineCount: 12, RunningCount: 8,
		}
		if i == 18 || i == 27 {
			sample.MachineError = "请求超时"
		}
		m.Monitor.Samples = append(m.Monitor.Samples, sample)
	}
	m.Monitor.LastSuccessAt = checked
	return m
}

func monitorTester(t *testing.T, snapshot app.Snapshot) (*ui.Tester, *ui.Signal[app.Snapshot], *monitorTestActions) {
	t.Helper()
	state := ui.NewSignalFunc(snapshot, nil)
	actions := &monitorTestActions{}
	tt := ui.NewTester(func() { render(state, actions) }, 900, 640)
	t.Cleanup(tt.Close)
	return tt, state, actions
}

func TestMonitorLatestPartialFailureAndRecovery(t *testing.T) {
	m := monitorSnapshot()
	m.RefreshSeconds = 0
	m.MachineError, m.Machines, m.MachinesAt = "列表请求失败", nil, time.Time{}
	m.Monitor.Samples[29].MachineError = m.MachineError
	m.Monitor.ConsecutiveFailures = 1
	m.Monitor.LastSuccessAt = m.Monitor.Samples[28].At
	tt, state, a := monitorTester(t, m)
	viewClick(t, tt, "监控")
	for _, text := range []string{"监控总览", "仅手动刷新", "部分请求失败", "列表请求失败", "1 次", "PID  8104", "127.0.0.1:18081", "12-15 14:08:30", "12-15 15:08:29", "12-15 15:08:25", "2 个", "隧道：未启用"} {
		if !tt.HasText(text) {
			t.Errorf("missing %q from %q", text, tt.Texts())
		}
	}
	if tt.HasText("0 台机器") || tt.HasText("刷新成功") {
		t.Fatal("machine failure was displayed as an empty or successful result")
	}
	if info, found := tt.AccessNamed("刷新历史列表"); !found || info.SetSize != 30 {
		t.Fatalf("refresh history = %+v", info)
	}
	viewClick(t, tt, "刷新")
	m.Refreshing = true
	state.Set(m)
	tt.Frame()
	tt.Key(ui.Ctrl, ui.KeyR)
	if a.refreshes != 1 || !tt.HasText("正在刷新…") {
		t.Fatal("refresh guard or pending feedback lost")
	}
	next := monitorSnapshot()
	next.Monitor.Samples[28].MachineError = m.MachineError
	next.Status.LastError, next.Status.LastErrorAt = m.MachineError, m.Monitor.Samples[28].At
	state.Set(next)
	tt.Frame()
	if !tt.HasText("刷新已恢复") || !tt.HasText("历史错误") || tt.HasText("部分请求失败") || !tt.HasText("12 台机器 · 8 台运行中") || !tt.HasText("0 次") {
		t.Fatalf("recovery = %q", tt.Texts())
	}
	viewClick(t, tt, "去环境")
	if _, ok := tt.AccessNamed("机器列表"); !ok {
		t.Fatal("did not return to environment")
	}
}

func TestMonitorDiscoveryFirstCheckAndDisconnect(t *testing.T) {
	m := app.InitialSnapshot()
	m.Discovering, m.DiscoveryMessage = true, "正在验证本机 GAM…"
	tt, state, a := monitorTester(t, m)
	viewClick(t, tt, "监控")
	if discover, found := tt.AccessNamed("重新发现本机 GAM"); !found || !discover.Disabled || !tt.HasText(m.DiscoveryMessage) {
		t.Fatalf("discovery feedback = %q", tt.Texts())
	}
	m.Discovering, m.DiscoveryMessage = false, "未能验证本机 GAM"
	state.Set(m)
	tt.Frame()
	viewClick(t, tt, "重新发现本机 GAM")
	if a.discoveries != 1 || !tt.HasText(m.DiscoveryMessage) {
		t.Fatal("missing discovery result or action")
	}
	m.Configured, m.Refreshing, m.ProfileGeneration = true, true, 1
	state.Set(m)
	tt.Frame()
	if !tt.HasText("暂无刷新记录") || tt.HasText("刷新成功") || tt.HasText("0 台机器") || tt.HasText("0 次") {
		t.Fatalf("first poll = %q", tt.Texts())
	}
	m = monitorSnapshot()
	state.Set(m)
	tt.Frame()
	if !tt.HasText("刷新成功") || !tt.HasText("每 5 秒刷新") {
		t.Fatal("completed poll was not mounted")
	}
	viewClick(t, tt, "查看任务")
	if !tt.HasText("持久任务") {
		t.Fatal("session tasks shortcut did not open the task page")
	}
	viewClick(t, tt, "监控")
	state.Set(app.InitialSnapshot())
	tt.Frame()
	tt.Key(ui.Ctrl, ui.KeyR)
	if a.refreshes != 0 || !tt.HasText("尚未连接 GAM") || tt.HasText("刷新历史") || tt.HasText("8104") {
		t.Fatalf("disconnected session = %q", tt.Texts())
	}
	viewClick(t, tt, "打开连接设置")
	if !tt.HasText("连接设置") || !tt.HasText("Bearer 令牌") {
		t.Fatal("connection guide did not open the connection editor")
	}
}

func TestMonitorSeparatesServiceStatesFromRequestResults(t *testing.T) {
	m := monitorSnapshot()
	m.Status.Service, m.Status.LocalAPI, m.Status.Tunnel = app.Stopped, app.Disconnected, app.Failed
	m.Monitor.Samples[29].Service, m.Monitor.Samples[29].LocalAPI, m.Monitor.Samples[29].Tunnel = app.Stopped, app.Disconnected, app.Failed
	tt, state, _ := monitorTester(t, m)
	viewClick(t, tt, "监控")
	if !tt.HasText("刷新成功") || !tt.HasText("服务：已停止") || !tt.HasText("本地 API：未连接") || !tt.HasText("隧道：错误") {
		t.Fatalf("successful read of unavailable service = %q", tt.Texts())
	}
	next := monitorSnapshot()
	next.Status = app.Status{Service: app.Unknown, LocalAPI: app.Unavailable, Tunnel: app.Unknown, CurrentError: "管理请求超时"}
	next.Monitor.Samples[29] = app.PollSample{
		At: m.Status.CheckedAt, Duration: 2 * time.Second, Service: app.Unknown, LocalAPI: app.Unavailable, Tunnel: app.Unknown,
		StatusError: next.Status.CurrentError, MachineCount: 12, RunningCount: 8,
	}
	next.Monitor.ConsecutiveFailures, next.Monitor.LastSuccessAt = 1, next.Monitor.Samples[28].At
	state.Set(next)
	tt.Frame()
	if !tt.HasText("部分请求失败") || !tt.HasText("管理请求超时") || !tt.HasText("本地 API：状态接口不可用") || !tt.HasText("状态失败") || !tt.HasText("12 台机器 · 8 台运行中") {
		t.Fatalf("status failure with working machine list = %q", tt.Texts())
	}
	next.MachineError = "列表请求超时"
	next.Machines = nil
	next.Monitor.Samples = append(next.Monitor.Samples[1:30:30], app.PollSample{
		At: m.Status.CheckedAt.Add(5 * time.Second), Duration: 8 * time.Second, StatusError: next.Status.CurrentError, MachineError: next.MachineError,
	})
	next.Monitor.ConsecutiveFailures++
	state.Set(next)
	tt.Frame()
	if !tt.HasText("刷新失败") || !tt.HasText("2 次") || !tt.HasText("均失败") || !tt.HasText("列表请求超时") || !tt.HasText("最新 8.00 s") {
		t.Fatalf("both requests failed = %q", tt.Texts())
	}
	first, firstOK := tt.AccessByRole(ui.RoleText, "15:08:35")
	second, secondOK := tt.AccessByRole(ui.RoleText, "15:08:30")
	if !firstOK || !secondOK || first.Offscreen || first.Bounds.Y >= second.Bounds.Y {
		t.Fatalf("newest poll is not at the top after refresh: first=%+v second=%+v", first, second)
	}
}

func TestMonitorScrollToOldestAndChangeEndpoint(t *testing.T) {
	m := monitorSnapshot()
	tt, state, _ := monitorTester(t, m)
	viewClick(t, tt, "监控")
	history, found := tt.AccessNamed("刷新历史列表")
	if !found || history.Offscreen || history.Bounds.Empty() {
		t.Fatal("history table is not visible")
	}
	tt.Scroll(history.Bounds.Center(), 0, 1200)
	oldest := m.Monitor.Samples[0].At.Local().Format("15:04:05")
	if row, found := tt.AccessByRole(ui.RoleText, oldest); !found || row.Offscreen {
		t.Fatalf("cannot reach oldest of 30 samples: %s", oldest)
	}
	m.ProfileGeneration++
	m.Monitor.Samples = m.Monitor.Samples[29:]
	state.Set(m)
	tt.Frame()
	if table, _ := tt.AccessNamed("刷新历史列表"); table.SetSize != 1 || tt.HasText(oldest) || !tt.HasText("15:08:30") {
		t.Fatalf("endpoint change retained old samples or scroll: %q", tt.Texts())
	}
}
