package workbench

import (
	"cmp"
	"slices"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

var machineNetworks = []string{"", "none", "bridge"}

type machineConfigEditor struct {
	image, workspace, raw         *ui.Signal[string]
	cpu, memory, pids, tmpfs, shm *ui.Signal[string]
	network                       *ui.Signal[int]
	formErr, jsonErr, submitErr   *ui.Signal[string]
}

func machineConfigDialog(w *workflowUI, open *ui.Signal[bool]) {
	ui.Dialog(open, func(dialog ui.Element) {
		target := w.state.Peek().Target()
		e := &machineConfigEditor{
			image: ui.NewSignal(""), workspace: ui.NewSignal(""), raw: ui.NewSignal("{}"),
			cpu: ui.NewSignal(""), memory: ui.NewSignal(""), pids: ui.NewSignal(""),
			tmpfs: ui.NewSignal(""), shm: ui.NewSignal(""), network: ui.NewSignal(0),
			formErr: ui.NewSignal(""), jsonErr: ui.NewSignal(""), submitErr: ui.NewSignal(""),
		}
		dialog.Label("创建容器机器").Style(s.Width(720), s.MaxWidth(720), s.Height(536), s.Gap(10))
		ui.Text("创建容器机器").Style(heading)
		ui.ScrollView().Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0), s.Height(0)).Children(func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(12), s.Padding(3)).Children(func() {
				e.identityFields(w.state)
				ui.Divider()
				e.resourceFields()
			})
		})
		e.feedback(w.state)
		blocked := func() bool {
			model := w.state.Get()
			return model.Target() != target || !app.ContainerAvailable(model) || model.MachineAction.Busy || e.formErr.Get() != "" || e.jsonErr.Get() != ""
		}
		ui.Row().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
			ui.Spacer()
			ui.Button("取消").OnClick(func() { open.Set(false) })
			ui.PrimaryButton("提交创建").Disabled(blocked).OnClick(func() {
				if !open.Peek() || blocked() {
					return
				}
				config, err := app.ParseMachineConfig(e.image.Peek(), e.workspace.Peek(), e.raw.Peek())
				if err == nil {
					err = w.actions.ManageMachine(app.MachineCommand{Target: target, Kind: "create", Create: config})
				}
				if err != nil {
					e.submitErr.Set(err.Error())
					return
				}
				open.Set(false)
				w.result(nil)
			})
		})
	})
}

func (e *machineConfigEditor) identityFields(state *ui.Signal[app.Snapshot]) {
	workspaces := ui.NewMemoFunc(func() []string {
		ws := state.Get().Workspaces
		var ids []string
		if ws.Loaded && ws.Action.Error == "" {
			for _, item := range ws.Items {
				if item.ID != "" && item.ID != "local" {
					ids = append(ids, item.ID)
				}
			}
		}
		return ids
	}, slices.Equal[[]string])
	clearError := func() { e.submitErr.Set("") }
	// MyGo truncates pasted text at MaxLength. Allow one extra character
	// so an oversized paste fails validation instead of changing the request.
	ui.Row().Style(s.Width(s.Fill), s.Gap(12), s.Align(s.End)).Children(func() {
		machineConfigField("镜像", func() {
			ui.TextInput(e.image).MaxLength(513).OnChange(clearError).Placeholder("服务端允许的镜像").Label("机器镜像").Style(s.Width(s.Fill))
		})
		machineConfigField("工作区 ID", func() {
			ui.TextInput(e.workspace).MaxLength(257).OnChange(clearError).Placeholder("已有容器工作区 ID").Label("机器工作区 ID").Style(s.Width(s.Fill))
		})
		ui.PopoverMenuButton("选择工作区", func(m *ui.Menu) {
			for _, id := range workspaces.Peek() {
				m.Item(id).OnClick(func() {
					e.workspace.Set(id)
					clearError()
				})
			}
		}).Disabled(func() bool { return len(workspaces.Get()) == 0 }).Tooltip("可在工作区页面刷新列表")
	})
}

func machineConfigField(label string, field func()) {
	ui.Column().Style(s.Width(0), s.Grow(1), s.MinWidth(0), s.Gap(5)).Children(func() {
		ui.Text(label)
		field()
	})
}

func (e *machineConfigEditor) resourceFields() {
	row := s.Of(s.Width(s.Fill), s.Gap(12), s.Align(s.Center))
	ui.Row().Style(row).Children(func() {
		ui.Text("资源限制").Style(s.FontWeight(s.Semibold))
		ui.Text("留空或填 0 使用服务端默认值").Style(muted)
		ui.Spacer()
		ui.Button("重置资源").OnClick(func() {
			e.formErr.Set("")
			e.raw.Set("{}")
			e.editJSON()
		})
	})
	amount := func(label, hint string, text *ui.Signal[string]) {
		machineConfigField(label, func() {
			ui.TextInput(text).MaxLength(maxResourceDigits + 1).OnChange(e.editForm).Placeholder(hint).Label("机器" + label).Style(s.Width(s.Fill))
		})
	}
	ui.Column().Style(s.Width(s.Fill), s.Gap(12)).Disabled(func() bool { return e.jsonErr.Get() != "" }).Children(func() {
		ui.Row().Style(row).Children(func() {
			amount("CPU（核）", "最少 0.01，例如 0.5", e.cpu)
			amount("内存（MiB）", "至少 6 MiB", e.memory)
			amount("进程上限", "正整数", e.pids)
		})
		ui.Row().Style(row).Children(func() {
			machineConfigField("网络", func() {
				ui.Segmented(e.network, "默认", "none", "bridge").FillEqually().Label("机器网络模式").OnChange(e.editForm)
			})
			amount("tmpfs（MiB）", "/tmp", e.tmpfs)
			amount("shm（MiB）", "/dev/shm", e.shm)
		})
	})
	ui.Text("none 禁用网络，bridge 使用桥接。tmpfs 和 shm 共用内存额度。WSLC 不支持指定进程上限。").Style(muted)
	ui.Row().Style(row).Children(func() {
		ui.Text("资源 JSON").Style(s.FontWeight(s.Semibold))
		ui.Text("可直接编辑，与表单双向同步。提交下方配置，1 核 = 10⁹ 纳核，容量单位为字节。").Style(muted)
	})
	ui.TextArea(e.raw).MaxLength(app.MaxArgvBytes+1).OnChange(e.editJSON).Placeholder("{} 使用默认资源").Label("机器资源 JSON").
		Disabled(func() bool { return e.formErr.Get() != "" }).Style(s.Width(s.Fill), s.MinHeight(70), s.Height(70))
}

// MyGo only runs OnChange for user edits. Synchronize the other editor on
// success and lock it on failure so it cannot replace an unfinished draft.
func (e *machineConfigEditor) editForm() {
	e.submitErr.Set("")
	v := resourceValues{
		cpu: e.cpu.Peek(), memory: e.memory.Peek(), pids: e.pids.Peek(),
		tmpfs: e.tmpfs.Peek(), shm: e.shm.Peek(), network: machineNetworks[e.network.Peek()],
	}
	raw, err := v.json()
	if err == nil {
		_, err = app.ParseMachineResources(raw)
	}
	if err != nil {
		e.formErr.Set("表单未同步 · " + err.Error())
		return
	}
	e.formErr.Set("")
	e.raw.Set(raw)
}

func (e *machineConfigEditor) editJSON() {
	e.submitErr.Set("")
	v, err := parseResourceValues(e.raw.Peek())
	if err != nil {
		e.jsonErr.Set("JSON 未同步 · " + err.Error())
		return
	}
	e.jsonErr.Set("")
	e.cpu.Set(v.cpu)
	e.memory.Set(v.memory)
	e.pids.Set(v.pids)
	e.tmpfs.Set(v.tmpfs)
	e.shm.Set(v.shm)
	e.network.Set(slices.Index(machineNetworks, v.network))
}

func (e *machineConfigEditor) feedback(state *ui.Signal[app.Snapshot]) {
	problem := func() string { return cmp.Or(e.formErr.Get(), e.jsonErr.Get(), e.submitErr.Get()) }
	ui.Show(func() bool { return problem() != "" }, func() {
		ui.Text(problem).Style(s.FontSize(13), s.TextColor(s.Palette.Danger), s.BreakAll(true))
	}, func() {
		ui.Text(func() string {
			model := state.Get()
			switch {
			case !app.ContainerAvailable(model):
				return "容器后端能力尚未确定。请刷新机器和工作区，或先创建工作区。"
			case model.MachineAction.Busy:
				return "机器操作进行中，请稍候。"
			default:
				return "已观察到容器资源。镜像、资源及权限由服务端检查。"
			}
		}).Style(muted)
	})
}
