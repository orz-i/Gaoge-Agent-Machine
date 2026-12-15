package workbench

import (
	"fmt"
	"slices"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

func elapsed(duration time.Duration) string {
	switch {
	case duration >= time.Second:
		return fmt.Sprintf("%.2f s", duration.Seconds())
	case duration < time.Millisecond:
		return "<1 ms"
	default:
		return fmt.Sprintf("%d ms", duration.Round(time.Millisecond).Milliseconds())
	}
}

func pollResult(sample app.PollSample) string {
	switch {
	case sample.StatusError != "" && sample.MachineError != "":
		return "均失败"
	case sample.StatusError != "":
		return "状态失败"
	case sample.MachineError != "":
		return "列表失败"
	default:
		return "成功"
	}
}

func pollDescription(sample app.PollSample) string {
	result := monitorTime(sample.At) + " · " + elapsed(sample.Duration) + " · " + pollResult(sample)
	if sample.StatusError != "" {
		result += "\n" + sample.StatusError
	}
	if sample.MachineError != "" {
		result += "\n" + sample.MachineError
	}
	return result
}

func monitorTrend(samples *ui.Memo[[]app.PollSample]) {
	ui.Column().Style(cardStyle, s.Width(s.Fill), s.Padding(12, 14), s.Gap(8)).Children(func() {
		ui.Dynamic(func() {
			items := samples.Get()
			if len(items) == 0 {
				return
			}
			var peak time.Duration
			partial, failed := 0, 0
			for _, item := range items {
				peak = max(peak, item.Duration)
				switch {
				case item.StatusError != "" && item.MachineError != "":
					failed++
				case item.StatusError != "" || item.MachineError != "":
					partial++
				}
			}
			ui.Row().Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Center)).Children(func() {
				ui.Text("刷新耗时").Style(s.FontWeight(s.Semibold))
				ui.Text("最新在右").Style(muted)
				legend := func(name string, n int, color s.Color) {
					ui.Row().Style(s.Align(s.Center), s.Gap(5)).Children(func() {
						statusDot(func() s.Color { return color })
						ui.Text(fmt.Sprintf("%s %d", name, n)).Style(muted)
					})
				}
				legend("成功", len(items)-partial-failed, s.Palette.Accent)
				legend("部分失败", partial, s.Palette.Warning)
				legend("失败", failed, s.Palette.Danger)
				ui.Spacer()
				ui.Text("最新 " + elapsed(items[len(items)-1].Duration)).Style(s.FontWeight(s.Semibold))
				ui.Text("峰值 " + elapsed(peak)).Style(muted)
			})
			ui.Row().Label("刷新耗时趋势").Style(s.Width(s.Fill), s.Height(56), s.Align(s.End), s.Gap(5), s.Justify(s.End)).Children(func() {
				for _, item := range items {
					height := 56 * float32(item.Duration) / float32(max(peak, 1))
					ui.Box().Tooltip(pollDescription(item)).Style(
						s.Width(0), s.Grow(1), s.MaxWidth(36), s.Height(max(3, height)), s.Radius(3, 3, 0, 0),
						s.Background(pollColor(item.StatusError, item.MachineError).Alpha(0.78)),
					)
				}
			})
		})
	})
}

func monitorHistory(samples *ui.Memo[[]app.PollSample]) {
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
		ui.Text("刷新历史").Style(s.FontWeight(s.Semibold))
		ui.Text("仅本会话 · 保留最近 30 次").Style(muted)
		ui.Spacer()
		ui.Text("最新在前").Style(muted)
	})
	newestFirst := func() []app.PollSample {
		items := slices.Clone(samples.Get())
		slices.Reverse(items)
		return items
	}
	// beta.9 can collapse flexible columns if their minimums differ.
	columns := []ui.TableColumn{
		{Title: "检查时间", MinWidth: 90},
		{Title: "耗时", Width: 85},
		{Title: "服务", MinWidth: 90},
		{Title: "本地 API", Width: 125},
		{Title: "隧道", MinWidth: 90},
		{Title: "运行 / 总数", MinWidth: 90},
		{Title: "请求结果", MinWidth: 90},
	}
	scroll := ui.NewScrollState()
	table := ui.Table(newestFirst, func(p app.PollSample) time.Time { return p.At }, columns, func(p app.PollSample, col int) {
		machines := "—"
		if p.MachineError == "" {
			machines = fmt.Sprintf("%d / %d", p.RunningCount, p.MachineCount)
		}
		cells := [...]string{p.At.Local().Format("15:04:05"), elapsed(p.Duration), stateLabel(p.Service), stateLabel(p.LocalAPI), stateLabel(p.Tunnel), machines, pollResult(p)}
		if col == len(cells)-1 {
			ui.Row().Style(s.Align(s.Center), s.Gap(6)).Tooltip(pollDescription(p)).Children(func() {
				statusDot(func() s.Color { return pollColor(p.StatusError, p.MachineError) })
				ui.Text(cells[col]).Style(oneLine, s.FontSize(13))
			})
			return
		}
		ui.Text(cells[col]).Style(oneLine, s.FontSize(13)).Tooltip(pollDescription(p))
	}).RowLabel(pollDescription).Label("刷新历史列表").Style(s.Width(s.Fill), s.Height(0), s.Grow(1), s.MinHeight(74))
	// Follow new results at the top, but keep a scrolled reader's row in place.
	table.Rows.TrackScroll(scroll)
	table.KeepOffset(func() bool { return scroll.Y() == 0 })
}
