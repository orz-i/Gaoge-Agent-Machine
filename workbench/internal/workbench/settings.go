package workbench

import (
	"context"
	"errors"
	"fmt"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

func connectionForm(state *ui.Signal[app.Snapshot], actions Actions, name, endpoint, token, formError, page, selected *ui.Signal[string]) {
	settings, hasSettings := actions.(*settingsActions)
	window := ui.Current()
	alive := true
	var request uint64
	pending := ui.NewSignal(false)
	// Remounting the editor also discards MyGo's undo history for the secret.
	passwordVersion := ui.NewSignal(0)
	clearInput := func() {
		token.Set("")
		formError.Set("")
		passwordVersion.Set(passwordVersion.Peek() + 1)
	}
	ui.OnCleanup(func() { alive = false; token.Set(""); formError.Set("") })
	ui.Watch(func() bool { return state.Get().Configured }, func(connected, wasConnected bool) {
		if !connected && wasConnected {
			clearInput()
		}
	})
	manual := func() {
		formError.Set("")
		if hasSettings {
			settings.onLoad = nil
		}
	}
	connect := func() {
		manual()
		profile, err := app.NewProfile(name.Peek(), endpoint.Peek(), token.Peek())
		clearInput()
		if err != nil {
			formError.Set(err.Error())
			return
		}
		request++
		id := request
		pending.Set(true)
		actions.ConnectAsync(profile, func(err error) {
			window.Post(func() {
				if !alive || request != id {
					return
				}
				pending.Set(false)
				if err != nil {
					if !errors.Is(err, context.Canceled) {
						formError.Set(app.ConnectionErrorMessage(err))
					}
					return
				}
				selected.Set("")
				window.Toast("已应用连接，正在读取服务状态…")
				page.Set("machines")
			})
		})
	}
	card := s.Of(cardStyle, s.Width(0), s.Grow(1), s.MinWidth(0), s.Gap(9), s.Padding(14))
	ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		ui.Column().Style(panel).Children(func() {
			ui.Text("连接设置").Style(heading)
			ui.Text(func() string {
				model := state.Get()
				if !model.Configured {
					return "尚未配置连接"
				}
				return "当前配置：" + model.Profile.Name + " · " + model.Profile.Endpoint
			}).Style(muted, oneLine).Selectable()
			ui.Row().Style(s.Width(s.Fill), s.Gap(12), s.Align(s.Stretch)).Children(func() {
				ui.Column().Style(card).Children(func() {
					localDiscoveryForm(state, settings, func() {
						request++
						pending.Set(false)
						clearInput()
						actions.RediscoverLocal()
					})
					if hasSettings {
						ui.Divider()
						preferencesForm(settings)
					}
				})
				ui.Column().Style(card).Children(func() {
					manualConnectionFields(name, endpoint, token, passwordVersion, manual)
					ui.Row().Style(s.Gap(8)).Children(func() {
						ui.PrimaryButton("应用连接").Disabled(pending).OnClick(connect)
						ui.Button("清除输入").OnClick(clearInput).Tooltip("清除令牌和错误提示")
					})
					ui.Text(formError).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
				})
			})
		})
	})
}

func localDiscoveryForm(state *ui.Signal[app.Snapshot], settings *settingsActions, discover func()) {
	ui.Text("本机发现").Style(s.FontWeight(s.Bold))
	ui.Text("发现时会验证实时状态。未发现可用服务时，请手动设置连接。").Style(muted)
	if settings != nil {
		stateDirectoryInput(settings)
	} else {
		ui.Text("启动时在后台自动发现本机 GAM。").Style(muted)
	}
	ui.Button("重新发现本机 GAM").Disabled(func() bool {
		return state.Get().Discovering || settings != nil && settings.busy.Get()
	}).OnClick(discover)
	ui.Text(func() string {
		model := state.Get()
		if model.DiscoveryMessage != "" {
			return model.DiscoveryMessage
		}
		if model.Discovering {
			return "正在验证本机 GAM…"
		}
		return "验证成功后将切换到本机连接。"
	}).Style(muted)
}

func stateDirectoryInput(a *settingsActions) {
	ui.Text("本机 GAM 状态目录（--state-dir）")
	// A native picker can outlive its page. Ignore late results once the
	// form is gone or the user has changed the directory another way.
	alive := true
	ui.OnCleanup(func() { alive = false })
	picking := ui.NewSignal(false)
	ui.Row().Style(s.Width(s.Fill), s.Gap(6)).Disabled(a.busy).Children(func() {
		ui.TextInput(a.dir).MaxLength(app.MaxPathBytes).OnChange(a.edited).
			Placeholder("绝对路径，留空使用默认目录").Label("本机 GAM 状态目录").Style(s.Width(0), s.Grow(1), s.MinWidth(0))
		ui.Button("选择目录…").Disabled(picking).OnClick(func() {
			before := a.dir.Peek()
			picking.Set(true)
			go func() {
				selected, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Title: "选择本机 GAM 状态目录", Directory: true, ShowHiddenFiles: true})
				a.window.Post(func() {
					if !alive || a.ctx.Err() != nil {
						return
					}
					picking.Set(false)
					if a.busy.Peek() || before != a.dir.Peek() {
						return
					}
					if err != nil {
						a.problem.Set("目录选择失败，请直接填写绝对路径")
					} else if len(selected) == 1 && selected[0] != "" && selected[0] != before {
						a.dir.Set(selected[0])
						a.edited()
					}
				})
			}()
		})
	})
}

func preferencesForm(a *settingsActions) {
	ui.Text("本地偏好").Style(s.FontWeight(s.Bold))
	ui.Checkbox(a.auto, "启动时在后台自动发现本机 GAM").Disabled(a.busy).OnChange(a.edited)
	ui.Text("自动刷新间隔").Style(s.FontWeight(s.Semibold))
	labels := []string{"仅手动"}
	for _, seconds := range refreshChoices[1:] {
		labels = append(labels, fmt.Sprintf("%d 秒", seconds))
	}
	choices := ui.Segmented(a.interval, labels...).FillEqually()
	for i := range labels {
		choices.Choice(i).Style(s.Padding(5, 2), s.FontSize(12))
	}
	choices.Label("自动刷新间隔").Disabled(a.busy).OnChange(a.edited)
	ui.Row().Style(s.Gap(8)).Children(func() {
		ui.PrimaryButton("保存偏好").Disabled(a.busy).OnClick(func() {
			a.save(a.draft(), "偏好已保存，刷新间隔已生效")
		})
		ui.Button("恢复默认").Disabled(a.busy).OnClick(func() {
			a.save(app.DefaultPreferences(), "已恢复并保存默认偏好")
		})
	})
	ui.Show(func() bool { return a.problem.Get() != "" }, func() {
		ui.Text(a.problem).Style(s.FontSize(12), s.TextColor(s.Palette.Danger))
	}, func() {
		ui.Text(func() string {
			if msg := a.info.Get(); msg != "" {
				return msg
			}
			return "仅保存状态目录、启动发现和刷新间隔。"
		}).Style(muted)
	})
}

func manualConnectionFields(name, endpoint, token *ui.Signal[string], version *ui.Signal[int], edited func()) {
	ui.Text("手动设置连接").Style(s.FontWeight(s.Bold))
	ui.Text("远程节点须手动添加并使用 HTTPS。HTTP 仅支持回环 IP。").Style(muted)
	ui.Text("连接名称（最多 80 字）")
	ui.TextInput(name).MaxLength(80).OnChange(edited).Label("连接名称").Style(s.Width(s.Fill))
	ui.Text("管理 API 基础地址")
	ui.TextInput(endpoint).MaxLength(2048).OnChange(edited).Placeholder("http://127.0.0.1:<管理端口>").
		Label("API 基础地址").Style(s.Width(s.Fill))
	ui.Text("Bearer 令牌（隐藏输入）")
	ui.DynamicOn(version.Get, func(_ int) {
		ui.TextInput(token).MaxLength(8192).Password(true).OnChange(edited).Placeholder("仅输入令牌，不含 Bearer 前缀").
			Label("Bearer 令牌").Style(s.Width(s.Fill))
	})
	ui.Text("连接配置仅保留在本次会话内。令牌不会显示或写入文件。").Style(muted)
}
