package workbench

import (
	"fmt"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

type workflowUI struct {
	state   *ui.Signal[app.Snapshot]
	actions app.WorkflowActions
	error   *ui.Signal[string]
	open    *ui.Signal[bool]
	title   *ui.Signal[string]
	detail  *ui.Signal[string]
	pending func() error // UI-thread only; captures immutable target and input
}

func newWorkflowUI(state *ui.Signal[app.Snapshot], actions app.WorkflowActions) *workflowUI {
	w := &workflowUI{state: state, actions: actions, error: ui.NewSignal(""), open: ui.NewSignal(false), title: ui.NewSignal(""), detail: ui.NewSignal("")}
	ui.Watch(func() app.Target { return state.Get().Target() }, func(_, _ app.Target) {
		w.dismissConfirmation()
		w.error.Set("")
	})
	ui.Watch(func() string { return state.Get().SelectedTask }, func(_, _ string) {
		w.dismissConfirmation()
	})
	return w
}

func (w *workflowUI) result(err error) {
	if err != nil {
		w.error.Set(err.Error()) // controller validation uses fixed, safe copy
	} else {
		w.error.Set("")
	}
}

func (w *workflowUI) confirm(title, detail string, action func() error) {
	w.title.Set(title)
	w.detail.Set(detail)
	w.pending = action
	w.open.Set(true)
}

func (w *workflowUI) dismissConfirmation() {
	w.pending = nil
	w.open.Set(false)
}

func (w *workflowUI) dialog() {
	ui.AlertDialog(w.open, w.title, w.detail,
		ui.AlertButton{Label: "返回", OnClick: func() { w.pending = nil }},
		ui.AlertButton{Label: "确认执行", Destructive: true, OnClick: func() {
			action := w.pending
			w.pending = nil
			if action != nil {
				w.result(action())
			}
		}})
}

func actionStatus(get func() app.ActionState) {
	ui.Text(func() string { return get().Message }).Style(muted)
	ui.Text(func() string {
		a := get()
		if a.Error == "" {
			return ""
		}
		return a.Error + " · " + a.Details
	}).Style(s.TextColor(s.Palette.Danger))
}

func selectedMachine(snapshot app.Snapshot) (app.Machine, bool) {
	for _, m := range snapshot.Machines {
		if m.ID == snapshot.SelectedMachine {
			return m, true
		}
	}
	return app.Machine{}, false
}

func machineControls(w *workflowUI) {
	createOpen := ui.NewSignal(false)
	image, workspace := ui.NewSignal(""), ui.NewSignal("")
	limits := ui.NewSignal("{}")
	ui.Watch(func() app.Target { return w.state.Get().Target() }, func(_, _ app.Target) {
		createOpen.Set(false)
		image.Set("")
		workspace.Set("")
		limits.Set("{}")
	})
	ui.Row().Style(s.Gap(8)).Children(func() {
		ui.Button("创建机器…").Disabled(func() bool { return !w.state.Get().Configured || w.state.Get().MachineAction.Busy }).OnClick(func() { createOpen.Set(!createOpen.Peek()) })
		machineLifecycleControls(w)
	})
	ui.DynamicOn(createOpen.Get, func(open bool) {
		if !open {
			return
		}
		target := w.state.Peek().Target()
		ui.Row().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
			ui.TextInput(image).MaxLength(512).Placeholder("服务端允许的镜像").Label("机器镜像").Style(s.Grow(1))
			ui.TextInput(workspace).MaxLength(256).Placeholder("已有工作区 ID").Label("机器工作区 ID").Style(s.Grow(1))
			ui.Button("提交创建").Disabled(func() bool { return !app.ContainerAvailable(w.state.Get()) || w.state.Get().MachineAction.Busy }).OnClick(func() {
				config, err := app.ParseMachineConfig(image.Peek(), workspace.Peek(), limits.Peek())
				if err == nil {
					err = w.actions.ManageMachine(app.MachineCommand{Target: target, Kind: "create", Create: config})
				}
				w.result(err)
			})
		})
		ui.TextInput(limits).MaxLength(app.MaxArgvBytes).Placeholder(`{"memory":268435456,"network_mode":"none"}`).Label("机器资源 JSON").Style(s.Width(s.Fill))
		ui.Text("创建容器机器；镜像白名单、资源默认值和权限由服务端决定。local 机器不支持启停/移除。 ").Style(muted)
		ui.Text(func() string {
			if !app.ContainerAvailable(w.state.Get()) {
				return "容器后端能力尚未确定：API 无独立能力探测。请刷新机器和工作区，或先创建工作区以确认后端。"
			}
			return "已观察到容器资源；创建仍须服务端检查镜像、资源及权限。"
		}).Style(muted)
	})
	actionStatus(func() app.ActionState { return w.state.Get().MachineAction })
}

func workspacesView(w *workflowUI) {
	selected := ui.NewSignal("")
	ui.Watch(func() uint64 { return w.state.Get().ProfileGeneration }, func(_, _ uint64) { selected.Set("") })
	ui.Column().Style(panel, s.Height(s.Fill)).Children(func() {
		ui.Text("工作区管理").Style(heading)
		ui.Text("API 仅返回工作区 ID；未提供容量、配额或剩余空间。local 工作区不支持删除。 ").Style(muted)
		ui.Row().Style(s.Gap(8)).Children(func() {
			for _, op := range []struct{ kind, label string }{{"list", "刷新工作区"}, {"create", "创建工作区"}} {
				ui.Button(op.label).Disabled(func() bool { return !w.state.Get().Configured || w.state.Get().Workspaces.Action.Busy }).OnClick(func() {
					w.result(w.actions.ManageWorkspace(w.state.Peek().ProfileGeneration, op.kind, ""))
				})
			}
			ui.Button("删除工作区…").Disabled(func() bool {
				return !w.state.Get().Configured || w.state.Get().Workspaces.Action.Busy || selected.Get() == "" || selected.Get() == "local"
			}).OnClick(func() {
				profile, id := w.state.Peek().ProfileGeneration, selected.Peek()
				w.confirm("永久删除工作区", "目标工作区 ID："+id+"。成功时删除工作区卷及全部数据，可能包含容器挂载的工作区数据，无法撤销。占用中的工作区可能被后端拒绝；请先核对机器绑定并备份。", func() error {
					return w.actions.ManageWorkspace(profile, "remove", id)
				})
			})
		})
		actionStatus(func() app.ActionState { return w.state.Get().Workspaces.Action })
		ui.Text(func() string {
			if !w.state.Get().Workspaces.Loaded {
				return "点击刷新工作区读取当前端点"
			}
			return fmt.Sprintf("本端点返回 %d 个工作区；机器绑定关系可在环境列表中查看", len(w.state.Get().Workspaces.Items))
		}).Style(muted)
		ui.Table(func() []v1.Workspace { return w.state.Get().Workspaces.Items }, func(v v1.Workspace) string { return v.ID },
			[]ui.TableColumn{{Title: "工作区 ID", MinWidth: 280}}, func(v v1.Workspace, _ int) { ui.Text(v.ID) }).
			Select(selected).RowLabel(func(v v1.Workspace) string { return v.ID }).Label("工作区列表").Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(100))
	})
}

func machineLifecycleControls(w *workflowUI) {
	for _, op := range []struct{ kind, label string }{{"start", "启动"}, {"stop", "停止"}, {"remove", "移除机器…"}} {
		ui.Button(op.label).Disabled(func() bool {
			snapshot := w.state.Get()
			m, found := selectedMachine(snapshot)
			return !snapshot.Configured || !found || !app.ContainerMachine(m) || snapshot.MachineAction.Busy ||
				(op.kind == "start" && m.State != "stopped") || (op.kind == "stop" && m.State != "running")
		}).OnClick(func() {
			snapshot := w.state.Peek()
			cmd := app.MachineCommand{Target: snapshot.Target(), Kind: op.kind}
			if op.kind == "remove" || op.kind == "stop" {
				m, _ := selectedMachine(snapshot)
				detail := "停止机器 " + m.ID + " 将中断该机器的进程和连接，可能影响运行中的任务。"
				if op.kind == "remove" {
					detail = "移除机器 " + m.ID + " 将删除容器及其可写层（含任务状态/输出），中断进程和连接。工作区 " + value(m.Workspace) + " 将保留，由工作区页面单独管理。"
				}
				w.confirm(op.label, detail, func() error { return w.actions.ManageMachine(cmd) })
			} else {
				w.result(w.actions.ManageMachine(cmd))
			}
		})
	}
}
