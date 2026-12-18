package workbench

import (
	"fmt"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

var machineFilters = [...]string{"", "running", "stopped", "created"}

func filterMachines(machines []app.Machine, query, status string) []app.Machine {
	terms := strings.Fields(strings.ToLower(query))
	if len(terms) == 0 && status == "" {
		return machines
	}
	var matches []app.Machine
	for _, m := range machines {
		if status != "" && m.State != status {
			continue
		}
		if len(terms) > 0 {
			fields := strings.ToLower(strings.Join([]string{
				m.ID, m.Backend, m.Workspace, m.Image, m.State, machineState(m.State), m.OS, m.Arch, m.Shell,
			}, " "))
			if slices.ContainsFunc(terms, func(term string) bool { return !strings.Contains(fields, term) }) {
				continue
			}
		}
		matches = append(matches, m)
	}
	return matches
}

func machineCounts(model app.Snapshot) string {
	if model.MachineError != "" || (model.MachinesAt.IsZero() && len(model.Machines) == 0) {
		return "—"
	}
	running := 0
	for _, m := range model.Machines {
		if m.State == "running" {
			running++
		}
	}
	return fmt.Sprintf("%d 台机器 · %d 台运行中", len(model.Machines), running)
}

func machineRowMissing(model app.Snapshot, id string) bool {
	return id != "" && (model.MachineError != "" || !slices.ContainsFunc(model.Machines, func(m app.Machine) bool {
		return m.ID == id
	}))
}

func machinesView(state *ui.Signal[app.Snapshot], selected *ui.Signal[string], tab *ui.Signal[int], page *ui.Signal[string], actions Actions, terminal *terminalBinding, workflows *workflowUI) {
	ui.Column().Style(panel, s.Height(s.Fill), s.Gap(8)).Children(func() {
		ui.Show(func() bool { return state.Get().Configured }, func() {
			// Replacing a connection also replaces the search, table scroll and
			// forms, even when the next endpoint reuses the same machine ID.
			ui.DynamicOn(func() uint64 { return state.Get().ProfileGeneration }, func(_ uint64) {
				expanded := ui.NewSignal(false)
				blocked := machineBrowser(workflows, selected, expanded, actions.SelectMachine)
				machineTabs(tab, selected, expanded, blocked)
				ui.TabPanels(tab,
					func() { machineDetails(state, selected) },
					func() { connectionDetails(state, page) },
					func() { terminalPanel(state, selected, actions, terminal) },
					func() { filesView(workflows) },
				).Disabled(func() bool { return tab.Get() >= 2 && blocked() }).Style(machinePanelStyle(tab))
			})
		}, func() {
			ui.Text("环境").Style(heading)
			connectionGuide(state, page, actions)
		})
	})
}

func machineBrowser(w *workflowUI, selected *ui.Signal[string], expanded *ui.Signal[bool], selectMachine func(string)) func() bool {
	query, status := ui.NewSignal(""), ui.NewSignal(0)
	filtered := func() bool { return strings.TrimSpace(query.Get()) != "" || status.Get() != 0 }
	rows := ui.NewMemoFunc(func() []app.Machine {
		return filterMachines(w.state.Get().Machines, query.Get(), machineFilters[status.Get()])
	}, slices.Equal[[]app.Machine])
	// A failed poll invalidates row confirmations but doesn't prove that a
	// filter hid the machine. Keep drafts and the current panel in place.
	missing := ui.NewMemo(func() bool {
		model := w.state.Get()
		return machineRowMissing(model, model.SelectedMachine)
	})
	ui.Watch(missing.Get, func(lost, _ bool) {
		if lost {
			w.dismissConfirmation()
		}
	})
	hidden := ui.NewMemo(func() bool {
		id := selected.Get()
		return id != "" && filtered() && !missing.Get() && !slices.ContainsFunc(rows.Get(), func(m app.Machine) bool { return m.ID == id })
	})
	// Filtering must not close an open terminal. Keep the selection, but
	// block its controls while hidden or awaiting the new target snapshot.
	blocked := func() bool { return hidden.Get() || selected.Get() != w.state.Get().SelectedMachine }
	ui.Watch(blocked, func(on, _ bool) {
		if on {
			w.dismissConfirmation()
			expanded.Set(false)
		}
	})
	ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Hidden(expanded).Children(func() {
		machineSearch(w.state, query, status, rows, hidden.Get, filtered)
		ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Disabled(blocked).Children(func() { machineControls(w, blocked) })
	})
	ui.Column().Style(s.Width(s.Fill), s.Height(0), s.Grow(1), s.MinHeight(76)).Hidden(expanded).Children(func() {
		machineList(w.state, rows, selected, selectMachine)
	})
	return blocked
}

func machineTabs(tab *ui.Signal[int], selected *ui.Signal[string], expanded *ui.Signal[bool], blocked func() bool) {
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12)).Children(func() {
		ui.Tabs(tab, "机器详情", "连接状态", "终端", "文件").OnChange(func() { expanded.Set(false) })
		ui.Show(func() bool { return tab.Get() >= 2 }, func() {
			ui.Text(func() string { return "当前机器  " + value(selected.Get()) }).Style(muted, oneLine, s.Width(0), s.Grow(1)).Tooltip(selected)
			ui.Button(func() string {
				if expanded.Get() {
					return "显示机器列表"
				}
				return "展开面板"
			}).Disabled(blocked).OnClick(func() { expanded.Set(!expanded.Peek()) })
		})
	})
}

func machinePanelStyle(tab *ui.Signal[int]) s.Attr {
	return s.Of(cardStyle, s.Width(s.Fill), s.Height(0), s.MinHeight(84), s.Overflow(s.Clip),
		s.Grow(func() float32 {
			if tab.Get() >= 2 {
				return 2.5
			}
			return 0.55
		}),
		s.Padding(func() float32 {
			if tab.Get() == 2 {
				return 8
			}
			return 0
		}),
	)
}

func machineSearch(state *ui.Signal[app.Snapshot], query *ui.Signal[string], status *ui.Signal[int], rows *ui.Memo[[]app.Machine], hidden, filtered func() bool) {
	ui.Row().Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Center), s.MinHeight(34)).Children(func() {
		ui.Text("环境").Style(heading)
		ui.Text(func() string {
			if filtered() && state.Get().MachineError == "" {
				return fmt.Sprintf("显示 %d / %d 台", len(rows.Get()), len(state.Get().Machines))
			}
			return machineCounts(state.Get())
		}).Role(ui.RoleStatus).Style(muted)
		ui.Spacer()
		ui.Show(hidden, func() {
			ui.Text("已选机器被筛选隐藏，清空筛选后可操作").Role(ui.RoleStatus).Style(s.FontSize(13))
		})
		ui.Show(filtered, func() {
			ui.Button("清空筛选").OnClick(func() { query.Set(""); status.Set(0) })
		})
	})
	ui.Row().Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Center)).Children(func() {
		search := ui.SearchField(query).MaxLength(512).Placeholder("搜索机器 ID、工作区、镜像、后端或状态").Label("搜索机器")
		search.Style(s.Grow(1), s.Width(0), s.MinWidth(0))
		ui.Shortcut(ui.Cmd, ui.KeyF, func() { search.Focus() })
		labels := []string{"全部"}
		for _, code := range machineFilters[1:] {
			labels = append(labels, machineState(code))
		}
		ui.Segmented(status, labels...).Label("机器状态筛选")
	})
	ui.Show(func() bool { return state.Get().Status.CurrentError != "" && state.Get().MachineError == "" }, func() {
		ui.Text(func() string { return "管理状态读取失败 · " + state.Get().Status.CurrentError }).Style(muted, s.BreakAll(true))
	})
}

func machineList(state *ui.Signal[app.Snapshot], rows *ui.Memo[[]app.Machine], selected *ui.Signal[string], selectMachine func(string)) {
	space := s.Of(s.Width(s.Fill), s.Height(s.Fill))
	ui.Show(func() bool { return state.Get().MachineError == "" && len(rows.Get()) != 0 }, func() {
		columns := []ui.TableColumn{
			{Title: "机器", MinWidth: 138},
			{Title: "后端", Width: 104},
			{Title: "状态", Width: 100},
			{Title: "工作区", MinWidth: 138},
			{Title: "镜像", MinWidth: 138},
		}
		ui.Table(rows, func(m app.Machine) string { return m.ID }, columns, func(m app.Machine, col int) {
			text := value([...]string{m.ID, m.Backend, machineState(m.State), m.Workspace, m.Image}[col])
			if col == 1 && m.Backend == "android" {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center)).Children(func() {
					ui.Badge("Android").Tooltip("Android 移动设备").Style(s.Background(s.Palette.Accent.Alpha(0.12)), s.TextColor(s.Palette.Accent))
				})
				return
			}
			if col == 2 {
				ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(6)).Children(func() {
					statusDot(func() s.Color { return stateColor(app.State(m.State)) })
					ui.Text(text).Style(oneLine).Tooltip(text)
				})
				return
			}
			ui.Text(text).Style(oneLine, s.Width(s.Fill)).Tooltip(text)
		}).Select(selected).RowLabel(func(m app.Machine) string { return m.ID }).Label("机器列表").Style(space).
			OnChange(func() { selectMachine(selected.Peek()) })
	}, func() {
		ui.Column().Style(cardStyle, space, s.Justify(s.Center), s.Align(s.Center), s.Padding(12)).Children(func() {
			ui.Text(func() string {
				model := state.Get()
				switch {
				case model.MachineError != "":
					return "机器列表读取失败 · " + model.MachineError
				case len(model.Machines) > 0:
					return "没有匹配的机器，试试其他关键词或清空筛选。"
				case !model.MachinesAt.IsZero():
					return "此端点没有机器"
				case model.Refreshing:
					return "正在读取机器列表…"
				default:
					return "尚未读取机器列表，请点击刷新。"
				}
			}).Style(s.BreakAll(true), s.TextColor(func() s.Color {
				if state.Get().MachineError != "" {
					return s.Palette.Danger
				}
				return s.Palette.TextMuted
			}))
		})
	})
}
