// Package workbench is the native MyGo presentation layer. It consumes only
// credential-free app snapshots and submits connection/refresh commands.
package workbench

import (
	"context"
	"fmt"
	"sync"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

// Actions keeps the view testable without a network or a running GAM service.
type Actions interface {
	app.WorkflowActions
	Connect(app.Profile) error
	RediscoverLocal()
	Refresh()
	Disconnect()
	SelectMachine(string)
	OpenTerminal(cols, rows int) error
	CloseTerminal()
	TerminalCurrent(*app.TerminalConn) bool
}

// View binds one controller to a window. Disposal cancels its session and
// registers bounded desktop cleanup to drain after the native event loop.
func View(parent context.Context, cleanup *sync.WaitGroup) func() {
	return func() {
		ctx, cancel := context.WithCancel(parent)
		uictx := ui.Current()
		state := ui.NewSignalFunc(app.InitialSnapshot(), nil)
		alive := true // read/written only on the UI thread
		controller := app.NewController(ctx, func(next app.Snapshot) {
			uictx.Post(func() {
				if alive && next.Revision > state.Peek().Revision {
					state.Set(next)
				}
			})
		})
		controller.DiscoverLocal()
		ui.OnCleanup(func() {
			alive = false
			cancel()
			controller.Close()
			cleanup.Go(controller.WaitDesktop)
		})
		render(state, controller)
	}
}

var (
	muted   = s.Of(s.FontSize(12), s.TextColor(s.Palette.TextMuted))
	heading = s.Of(s.FontSize(18), s.FontWeight(s.Bold))
	panel   = s.Of(s.Width(s.Fill), s.Gap(10), s.Padding(16))
)

func render(state *ui.Signal[app.Snapshot], actions Actions) {
	page := ui.NewSignal("machines")
	selected := ui.NewSignal(state.Peek().SelectedMachine)
	terminal := bindTerminal(state, actions)
	tab := ui.NewSignal(0)
	ui.Watch(func() app.Target { return state.Get().Target() }, func(next, prev app.Target) {
		selected.Set(next.MachineID)
		if next.Profile != prev.Profile {
			tab.Set(0)
		}
	})
	// A click on an obsolete row can be rejected without changing Target.
	// Reconcile against the full list even while another page is mounted.
	ui.Watch(func() bool {
		model, id := state.Get(), selected.Get()
		return id != model.SelectedMachine && machineRowMissing(model, id)
	}, func(stale, _ bool) {
		if stale {
			selected.Set(state.Peek().SelectedMachine)
		}
	})
	name := ui.NewSignal("本地 GAM")
	endpoint := ui.NewSignal("")
	token := ui.NewSignal("")
	formError := ui.NewSignal("")
	workflows := newWorkflowUI(state, actions)
	refresh := func() {
		if state.Peek().Configured && !state.Peek().Refreshing {
			actions.Refresh()
		}
	}
	ui.Shortcut(ui.Ctrl, ui.KeyR, refresh)
	if ui.Cmd != ui.Ctrl {
		ui.Shortcut(ui.Cmd, ui.KeyR, refresh)
	}
	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(s.Palette.Background)).Children(func() {
		workbenchToolbar(state, page, refresh, func() {
			actions.Disconnect()
			selected.Set("")
		})
		ui.Show(func() bool { return workflows.error.Get() != "" }, func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(10), s.Padding(4, 16), s.Background(s.Palette.Danger.Alpha(0.08))).Children(func() {
				ui.Text(workflows.error).Role(ui.RoleAlert).Style(s.TextColor(s.Palette.Danger), s.Grow(1), s.MinWidth(0), s.BreakAll(true)).Selectable()
				ui.Button("关闭提示").OnClick(func() { workflows.error.Set("") })
			})
		})
		ui.Row().Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0)).Children(func() {
			workbenchSidebar(page)
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Height(s.Fill)).Children(func() {
				ui.DynamicOn(page.Get, func(current string) {
					switch current {
					case "connections":
						connectionForm(state, actions, name, endpoint, token, formError, page, selected)
					case "monitor":
						monitorView(state, page, actions)
					case "workspaces":
						workspacesView(workflows)
					case "files":
						filesView(workflows)
					case "tasks":
						tasksView(workflows)
					case "desktop":
						desktopView(workflows)
					default:
						machinesView(state, selected, tab, page, actions, terminal, workflows)
					}
				})
			})
		})
		statusBar(state)
	})
	workflows.dialog()
}

func connectionForm(state *ui.Signal[app.Snapshot], actions Actions, name, endpoint, token, formError, page, selected *ui.Signal[string]) {
	ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		ui.Column().Style(panel, s.MaxWidth(700)).Children(func() {
			ui.Text("连接设置").Style(heading)
			ui.Text("输入已启动 GAM 管理服务的地址与令牌。配置仅保留在本次会话内。")
			ui.Text("连接名称")
			ui.TextInput(name).MaxLength(80).Label("连接名称").Style(s.Width(s.Fill))
			ui.Text("API 基础地址")
			endpointInput := ui.TextInput(endpoint).MaxLength(2048).Placeholder("http://127.0.0.1:<管理端口>")
			endpointInput.Label("API 基础地址").Style(s.Width(s.Fill))
			ui.Text("Bearer 令牌")
			ui.TextInput(token).MaxLength(8192).Password(true).Label("Bearer 令牌").Style(s.Width(s.Fill))
			ui.Text("HTTP 仅支持回环 IP；远程地址须为 HTTPS。令牌不会显示或写入文件。 ").Style(muted)
			ui.Text(formError).Style(s.TextColor(s.Palette.Danger))
			ui.Row().Style(s.Gap(8)).Children(func() {
				ui.PrimaryButton("应用连接").OnClick(func() {
					profile, err := app.NewProfile(name.Peek(), endpoint.Peek(), token.Peek())
					if err == nil {
						err = actions.Connect(profile)
					}
					if err != nil {
						formError.Set(err.Error())
						return
					}
					token.Set("")
					formError.Set("")
					selected.Set("")
					page.Set("machines")
				})
				ui.Button("清除输入").OnClick(func() { token.Set(""); formError.Set("") })
				ui.Button("重新发现本机 GAM").OnClick(func() {
					actions.RediscoverLocal()
					formError.Set("")
				})
			})
			ui.Text("启动时在后台自动发现本机 GAM，并验证实时状态；未发现可用服务时，请手动设置连接。远程节点须手动添加并使用 HTTPS。").Style(muted)
			ui.Text(func() string {
				if !state.Get().Configured {
					return "尚未配置连接"
				}
				return "当前配置：" + state.Get().Profile.Name + " · " + state.Get().Profile.Endpoint
			}).Style(muted)
		})
	})
}

func machineDetails(state *ui.Signal[app.Snapshot], selected *ui.Signal[string]) {
	ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		ui.Column().Style(panel, s.Gap(8)).Children(func() {
			ui.DynamicOn(func() app.Machine {
				model := state.Get()
				model.SelectedMachine = selected.Get()
				m, _ := selectedMachine(model)
				return m
			}, func(m app.Machine) {
				if m.ID == "" {
					ui.Text("尚未选择机器").Style(s.FontWeight(s.Semibold))
					ui.Text("在上方选择一台机器，查看配置或打开终端和文件。用方向键可切换机器。").Style(muted)
					return
				}
				ui.Text("机器："+m.ID).Style(s.FontWeight(s.Semibold), s.BreakAll(true)).Selectable()
				ui.Text("工作区：" + value(m.Workspace) + " · 镜像：" + value(m.Image)).Style(s.BreakAll(true)).Selectable()
				ui.Text("系统：" + value(m.OS) + " / " + value(m.Arch) + " · Shell：" + value(m.Shell)).Style(s.BreakAll(true)).Selectable()
				ui.Text(fmt.Sprintf("终端 %s · 浏览器 %s · 请到“桌面”页查询可协商的策略", yesNo(m.Terminal), yesNo(m.Browser))).Style(muted)
			})
		})
	})
}

func connectionDetails(state *ui.Signal[app.Snapshot], page *ui.Signal[string]) {
	ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		ui.Column().Style(panel, s.Gap(6)).Children(func() {
			ui.Row().Style(s.Width(s.Fill), s.Align(s.Center)).Children(func() {
				ui.Text(func() string { return "服务 / 进程：" + stateLabel(state.Get().Status.Service) })
				ui.Spacer()
				ui.Button("查看监控").OnClick(func() { page.Set("monitor") })
			})
			ui.Text(func() string {
				return "本地 API：" + stateLabel(state.Get().Status.LocalAPI) + " · 隧道：" + stateLabel(state.Get().Status.Tunnel)
			})
			ui.Text(func() string {
				if state.Get().Status.LastError == "" {
					return "最近错误：无记录"
				}
				return "最近错误：" + state.Get().Status.LastError + " · " + timestamp(state.Get().Status.LastErrorAt)
			}).Style(muted, s.BreakAll(true)).Selectable()
			ui.Text("连接状态仅采用管理状态接口的显式报告；机器列表可用不代表隧道已连接。 ").Style(muted)
		})
	})
}

func stateLabel(state app.State) string {
	switch state {
	case app.Unavailable:
		return "状态接口不可用"
	case app.Running:
		return "运行中"
	case app.Stopped:
		return "已停止"
	case app.Starting:
		return "启动中"
	case app.Connected:
		return "已连接"
	case app.Disconnected:
		return "未连接"
	case app.Connecting:
		return "连接中"
	case app.Disabled:
		return "未启用"
	case app.Failed:
		return "错误"
	default:
		return "未知"
	}
}

func machineState(state string) string {
	switch state {
	case "created":
		return "已创建"
	case "running":
		return "运行中"
	case "stopped":
		return "已停止"
	default:
		return value(state)
	}
}

func timestamp(t time.Time) string {
	if t.IsZero() {
		return "尚未检查"
	}
	return t.Local().Format("01-02 15:04:05")
}

func value(text string) string {
	if text == "" {
		return "—"
	}
	return text
}

func yesNo(on bool) string {
	if on {
		return "支持"
	}
	return "未报告"
}
