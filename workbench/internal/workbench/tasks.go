package workbench

import (
	"fmt"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

func taskState(t app.Task) string {
	if t.CancelPending && !t.Receipt.Terminal() {
		if t.Unconfirmed {
			return "正在取消 · 结果未确认"
		}
		return "正在取消"
	}
	if t.Receipt.State == "unknown" || t.Receipt.State == "" {
		return "未知 · 结果未确认"
	}
	if t.Unconfirmed {
		return "结果未确认 · 上次状态 " + string(t.Receipt.State)
	}
	switch t.Receipt.State {
	case "accepted":
		return "已接受"
	case "running":
		return "运行中"
	case "succeeded":
		return "已完成"
	case "failed":
		return "失败"
	case "cancelled":
		return "已取消"
	default:
		return "未知 · 结果未确认"
	}
}

func currentTask(snapshot app.Snapshot) (app.Task, bool) {
	for _, task := range snapshot.Tasks {
		if task.Key() == snapshot.SelectedTask {
			return task, true
		}
	}
	return app.Task{}, false
}

func tasksView(w *workflowUI) {
	ui.OnCleanup(w.actions.StopTaskOutput)
	argv, cwd, knownID := ui.NewSignal(""), ui.NewSignal("."), ui.NewSignal("")
	ui.Watch(func() app.Target { return w.state.Get().Target() }, func(_, _ app.Target) {
		argv.Set("")
		cwd.Set(".")
		knownID.Set("")
	})
	selected := ui.NewSignal(w.state.Peek().SelectedTask)
	ui.Watch(selected.Get, func(key, _ string) { w.actions.SelectTask(key) })
	ui.Watch(func() string { return w.state.Get().SelectedTask }, func(key, _ string) { selected.Set(key) })
	ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		ui.Column().Style(panel).Children(func() {
			ui.Text("持久任务").Style(heading)
			ui.Text("任务在服务端持久运行；关闭终端、窗口或输出连接不会取消任务。 ").Style(muted)
			ui.Text("这里只列出本桌面当前连接会话提交/查询过的 ID（最多 200 条），不是完整服务端历史。列表不落盘；重启、断开或切换连接后无法自动恢复历史，请自行保留机器 ID 和任务 ID，再按已知 ID 查询。 ").Style(muted)
			ui.Text(func() string {
				return "提交 / 已知 ID 查询的目标：" + value(w.state.Get().SelectedMachine) + "（在环境页面选择）"
			})
			ui.TextArea(argv).MaxLength(app.MaxArgvBytes).Placeholder(`["program", "argument"]；不隐式使用 shell`).Label("任务 JSON argv").Style(s.Width(s.Fill), s.Height(65))
			ui.Row().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
				ui.TextInput(cwd).MaxLength(app.MaxPathBytes).Placeholder("工作区相对 cwd").Label("任务 cwd").Style(s.Grow(1))
				ui.Button("提交新任务").Disabled(func() bool {
					snapshot := w.state.Get()
					m, found := selectedMachine(snapshot)
					if !snapshot.Configured || !found || !app.MachineEligible(m) {
						return true
					}
					for _, task := range snapshot.Tasks {
						if task.MachineID == m.ID && task.Busy && task.Unconfirmed {
							return true
						}
					}
					return false
				}).OnClick(func() {
					_, err := w.actions.SubmitTask(w.state.Peek().Target(), argv.Peek(), cwd.Peek())
					w.result(err)
				})
			})
			ui.Text("每次新提交生成一个 ID 并只发送一次；响应丢失后只查询原 ID，不自动重放命令。cwd 相对工作区，argv 是字符串数组。 ").Style(muted)
			ui.Row().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
				ui.TextInput(knownID).MaxLength(128).Placeholder("已知任务 ID（不重新提交）").Label("已知任务 ID").Style(s.Grow(1))
				ui.Button("按 ID 查询").Disabled(func() bool { return !w.state.Get().Configured || w.state.Get().SelectedMachine == "" }).OnClick(func() {
					w.result(w.actions.TrackTask(w.state.Peek().Target(), knownID.Peek()))
				})
			})
			// Keep one flexible column; beta.9 can collapse later flexible columns at narrow widths.
			ui.Table(func() []app.Task { return w.state.Get().Tasks }, func(t app.Task) string { return t.Key() },
				[]ui.TableColumn{
					{Title: "任务 ID", MinWidth: 250},
					{Title: "机器 ID", Width: 180, MinWidth: 150},
					{Title: "状态", Width: 200, MinWidth: 160},
				}, func(task app.Task, col int) {
					switch col {
					case 0:
						ui.Text(task.ID)
					case 1:
						ui.Text(task.MachineID)
					case 2:
						ui.Text(taskState(task))
					}
				}).Select(selected).RowLabel(func(t app.Task) string { return t.ID }).Label("本次会话任务列表").Style(s.Width(s.Fill), s.Height(170))
			taskDetails(w)
		})
	})
}

func taskDetails(w *workflowUI) {
	taskActions(w)
	ui.Text(func() string {
		t, found := currentTask(w.state.Get())
		if !found {
			return "尚未选择任务"
		}
		return "机器：" + t.MachineID + " · 任务 ID：" + t.ID + "\n" + taskState(t) + " · 服务端状态：" + value(string(t.Receipt.State)) + "\n" + t.Message
	})
	ui.Text(func() string {
		t, _ := currentTask(w.state.Get())
		if t.Receipt.ExitCode == nil {
			return "退出码：尚未观察到"
		}
		return fmt.Sprintf("原始退出码：%d · 信号：%s", *t.Receipt.ExitCode, value(t.Receipt.Signal))
	})
	ui.Text(func() string {
		t, _ := currentTask(w.state.Get())
		if t.Error != "" {
			return t.Error + " · " + t.Details
		}
		if t.Receipt.Error != "" {
			return "服务端任务错误：" + t.Receipt.Error
		}
		return ""
	}).Style(s.TextColor(s.Palette.Danger))
	ui.Text(func() string {
		t, _ := currentTask(w.state.Get())
		text := fmt.Sprintf("已消费字节偏移：stdout %d / stderr %d；恢复输出从这两个偏移继续。每路仅保留最后 128 KiB。", t.StdoutOffset, t.StderrOffset)
		if t.OutputTrimmed {
			text += " 桌面早期输出已裁剪。"
		}
		if t.Receipt.StdoutTruncated || t.Receipt.StderrTruncated {
			text += " 服务端报告输出已截断。"
		}
		return text
	}).Style(muted)
	for _, stream := range []string{"stdout", "stderr"} {
		ui.Text(stream)
		ui.ScrollView().Style(s.Width(s.Fill), s.Height(150), s.Background(s.Palette.Surface)).Children(func() {
			ui.Text(func() string {
				task, _ := currentTask(w.state.Get())
				text := task.Stdout
				if stream == "stderr" {
					text = task.Stderr
				}
				return strings.ToValidUTF8(text, "�")
			}).Style(s.Padding(8))
		})
	}
}

func taskActions(w *workflowUI) {
	ui.Row().Style(s.Gap(8)).Children(func() {
		for _, op := range []struct{ kind, label string }{{"query", "重试查询"}, {"output", "恢复输出"}, {"cancel", "取消任务…"}} {
			ui.Button(op.label).Disabled(func() bool {
				task, found := currentTask(w.state.Get())
				return !found || !w.state.Get().Configured || task.Busy || (op.kind == "cancel" && task.Receipt.Terminal()) || (op.kind == "output" && task.Streaming)
			}).OnClick(func() {
				snapshot := w.state.Peek()
				task, found := currentTask(snapshot)
				if !found {
					return
				}
				run := func() error { return w.actions.ManageTask(snapshot.ProfileGeneration, task.Key(), op.kind) }
				if op.kind == "cancel" {
					w.confirm("取消持久任务", "机器："+task.MachineID+"\n任务 ID："+task.ID+"\n将向服务端请求取消进程。请求响应不保证已取消；请查询最终结果。", run)
				} else {
					w.result(run())
				}
			})
		}
		ui.Button("停止观察输出").Disabled(func() bool { t, _ := currentTask(w.state.Get()); return !t.Streaming }).OnClick(w.actions.StopTaskOutput)
	})
}
