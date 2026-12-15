package workbench

import (
	"fmt"
	"slices"
	"strconv"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

func monitorView(state *ui.Signal[app.Snapshot], page *ui.Signal[string], actions Actions) {
	ui.Show(func() bool { return state.Get().Configured }, func() {
		ui.DynamicOn(func() uint64 { return state.Get().ProfileGeneration }, func(_ uint64) {
			ui.Column().Style(panel, s.Height(s.Fill), s.Gap(12)).Children(func() {
				monitorHeader(state, page)
				monitorStatus(state)
				monitorMetrics(state)
				samples := ui.NewMemoFunc(func() []app.PollSample { return state.Get().Monitor.Samples }, slices.Equal[[]app.PollSample])
				ui.Show(func() bool { return len(samples.Get()) > 0 }, func() {
					monitorTrend(samples)
					monitorHistory(samples)
				}, func() { emptyMonitor(state) })
			})
		})
	}, func() {
		ui.Column().Style(panel, s.Height(s.Fill)).Children(func() {
			ui.Text("监控总览").Style(heading)
			connectionGuide(state, page, actions)
		})
	})
}

func emptyMonitor(state *ui.Signal[app.Snapshot]) {
	ui.Column().Style(cardStyle, s.Width(s.Fill), s.Padding(32), s.Align(s.Center), s.Gap(10)).Children(func() {
		ui.Icon(monitorIcon).Style(s.Width(28), s.Height(28), s.TextColor(s.Palette.Accent))
		ui.Text("暂无刷新记录").Style(s.FontWeight(s.Semibold))
		ui.Text(func() string {
			if state.Get().Refreshing {
				return "正在读取管理状态和机器列表…"
			}
			return "点击工具栏的刷新，查看耗时趋势和请求历史。"
		}).Style(muted)
	})
}

func monitorHeader(state *ui.Signal[app.Snapshot], page *ui.Signal[string]) {
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(10)).Children(func() {
		ui.Text("监控总览").Style(heading)
		ui.Text(func() string { return pollSummary(state.Get()) }).Role(ui.RoleStatus).Style(
			s.FontWeight(s.Semibold), s.Padding(4, 9), s.Radius(6), s.FontSize(13),
			s.Background(func() s.Color {
				model := state.Get()
				return pollColor(model.Status.CurrentError, model.MachineError).Alpha(0.12)
			}))
		ui.Spacer()
		ui.Button("查看任务").OnClick(func() { page.Set("tasks") })
		ui.Button("去环境").OnClick(func() { page.Set("machines") })
	})
	ui.Show(func() bool { return state.Get().Status.CurrentError != "" || state.Get().MachineError != "" }, func() {
		ui.Column().Style(s.Width(s.Fill), s.Padding(10, 14), s.Background(s.Palette.Danger.Alpha(0.08)), s.Radius(8), s.Gap(4)).Children(func() {
			ui.Show(func() bool { return state.Get().Status.CurrentError != "" }, func() {
				ui.Text(func() string { return "管理状态 · " + state.Get().Status.CurrentError }).Style(s.BreakAll(true)).Selectable()
			})
			ui.Show(func() bool { return state.Get().MachineError != "" }, func() {
				ui.Text(func() string { return "机器列表 · " + state.Get().MachineError }).Style(s.BreakAll(true)).Selectable()
			})
		})
	})
}

func pollSummary(model app.Snapshot) string {
	samples := model.Monitor.Samples
	switch {
	case model.Status.CurrentError != "" && model.MachineError != "":
		return "刷新失败"
	case model.Status.CurrentError != "" || model.MachineError != "":
		return "部分请求失败"
	case len(samples) == 0:
		return "等待首次刷新"
	case len(samples) > 1:
		previous := samples[len(samples)-2]
		if previous.StatusError != "" || previous.MachineError != "" {
			return "刷新已恢复"
		}
	}
	return "刷新成功"
}

func pollColor(statusError, machineError string) s.Color {
	switch {
	case statusError != "" && machineError != "":
		return s.Palette.Danger
	case statusError != "" || machineError != "":
		return s.Palette.Warning
	default:
		return s.Palette.Accent
	}
}

func monitorTime(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return timestamp(t)
}

func monitorStatus(state *ui.Signal[app.Snapshot]) {
	ui.Row().Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Stretch)).Children(func() {
		component := func(title string, icon *ui.SVG, read func(app.Status) app.State, detail func(app.Status) string) {
			ui.Column().Style(cardStyle, s.Padding(14), s.Gap(8), s.Width(0), s.Grow(1), s.MinWidth(0)).Children(func() {
				ui.Row().Style(s.Align(s.Center), s.Gap(7)).Children(func() {
					ui.Icon(icon).Style(s.Width(16), s.Height(16), s.TextColor(s.Palette.TextMuted))
					ui.Text(title).Style(s.FontWeight(s.Semibold))
				})
				ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
					statusDot(func() s.Color { return stateColor(read(state.Get().Status)) })
					ui.Text(func() string { return stateLabel(read(state.Get().Status)) }).Style(heading)
				})
				caption := func() string { return detail(state.Get().Status) }
				ui.Text(caption).Style(muted, oneLine, s.Width(s.Fill)).Tooltip(caption).Selectable()
			})
		}
		component("服务进程", machinesIcon, func(m app.Status) app.State { return m.Service }, func(m app.Status) string {
			if m.PID <= 0 {
				return "PID  —"
			}
			return "PID  " + strconv.Itoa(m.PID)
		})
		component("本地 API", connectionIcon, func(m app.Status) app.State { return m.LocalAPI }, func(m app.Status) string {
			return "监听地址  " + value(m.LocalAddress)
		})
		component("隧道", monitorIcon, func(m app.Status) app.State { return m.Tunnel }, func(m app.Status) string {
			return "状态更新  " + monitorTime(m.UpdatedAt)
		})
	})
}

func monitorMetrics(state *ui.Signal[app.Snapshot]) {
	ui.Column().Style(s.Width(s.Fill), s.Gap(8), s.Padding(2, 0)).Children(func() {
		metric := func(title string, get func(app.Snapshot) string) {
			ui.Row().Style(s.Width(0), s.Grow(1), s.MinWidth(0), s.Gap(8), s.Align(s.Center)).Children(func() {
				ui.Text(title).Style(muted)
				text := func() string { return get(state.Get()) }
				ui.Text(text).Style(oneLine, s.FontSize(13), s.FontWeight(s.Semibold)).Tooltip(text)
			})
		}
		ui.Row().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
			metric("启动时间", func(m app.Snapshot) string { return monitorTime(m.Status.StartedAt) })
			metric("最近成功", func(m app.Snapshot) string { return monitorTime(m.Monitor.LastSuccessAt) })
			metric("连续失败", func(m app.Snapshot) string {
				if len(m.Monitor.Samples) == 0 {
					return "—"
				}
				return fmt.Sprintf("%d 次", m.Monitor.ConsecutiveFailures)
			})
		})
		ui.Row().Style(s.Width(s.Fill), s.Gap(12)).Children(func() {
			metric("环境资源", machineCounts)
			metric("本会话任务", func(m app.Snapshot) string { return fmt.Sprintf("%d 个", len(m.Tasks)) })
			metric("刷新模式", func(m app.Snapshot) string { return refreshMode(m.RefreshSeconds) })
		})
		ui.Show(func() bool {
			m := state.Get()
			return m.Status.LastError != "" && m.Status.CurrentError == "" && m.MachineError == ""
		}, func() {
			ui.Text(func() string {
				m := state.Get().Status
				return "历史错误  " + monitorTime(m.LastErrorAt) + "  ·  " + m.LastError
			}).Style(muted, s.BreakAll(true)).Selectable()
		})
	})
}
