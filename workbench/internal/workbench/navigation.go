package workbench

import (
	"fmt"
	"runtime"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

// SidebarItem tints these paths with the theme's accent and selection colors.
func lineIcon(path string) *ui.SVG {
	return ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 20 20" width="20" height="20"><path fill="none" stroke="#000" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" d="` + path + `"/></svg>`))
}

var (
	machinesIcon   = lineIcon("M2 3h16v5H2z M2 12h16v5H2z M5 5.5h1 M5 14.5h1")
	monitorIcon    = lineIcon("M1 10h4l3-7 4 14 3-7h4")
	workspacesIcon = lineIcon("M2 6l8-4 8 4-8 4z M2 10l8 4 8-4 M2 14l8 4 8-4")
	filesIcon      = lineIcon("M2 4h6l2 2h8v10H2z M2 8h16")
	tasksIcon      = lineIcon("M3 2h14v16H3z M6 6l1.5 1.5L10 5 M12 6.5h2 M6 12l1.5 1.5L10 11 M12 12.5h2")
	desktopIcon    = lineIcon("M2 3h16v11H2z M10 14v3 M6 17h8")
	mobileIcon     = lineIcon("M6 2h8a1.5 1.5 0 0 1 1.5 1.5v13A1.5 1.5 0 0 1 14 18H6a1.5 1.5 0 0 1-1.5-1.5v-13A1.5 1.5 0 0 1 6 2z M9.5 15h1")
	connectionIcon = lineIcon("M7 2v4 M13 2v4 M4 6h12 M5 6v3a5 5 0 0 0 10 0V6 M10 14v4")
	oneLine        = s.Of(s.MinWidth(0), s.SingleLine(true))
	cardStyle      = s.Of(s.Background(s.Palette.Surface), s.BorderWidth(1), s.BorderColor(s.Palette.Border), s.Radius(10))
)

func workbenchSidebar(page *ui.Signal[string]) {
	ui.Sidebar(page, func() {
		ui.SidebarSection("工作台", nil, func() {
			ui.SidebarItem("machines", machinesIcon, "环境")
			ui.SidebarItem("monitor", monitorIcon, "监控")
		})
		ui.SidebarSection("资源与操作", nil, func() {
			ui.SidebarItem("workspaces", workspacesIcon, "工作区")
			ui.SidebarItem("files", filesIcon, "文件")
			ui.SidebarItem("tasks", tasksIcon, "任务")
			ui.SidebarItem("desktop", desktopIcon, "桌面")
			ui.SidebarItem("mobile", mobileIcon, "移动端")
		})
		ui.SidebarSection("设置", nil, func() {
			ui.SidebarItem("connections", connectionIcon, "连接")
		})
	}).Label("主导航").Style(s.Width(156), s.Height(s.Fill), s.Gap(14), s.BorderWidth(0, 1, 0, 0), s.BorderColor(s.Palette.Border))
}

func workbenchToolbar(state *ui.Signal[app.Snapshot], page *ui.Signal[string], refresh, disconnect func()) {
	ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(12), s.Padding(8, 14), s.Shrink(0), s.BorderWidth(0, 0, 1, 0), s.BorderColor(s.Palette.Border)).Children(func() {
		ui.Text("GAM 工作台").Style(s.FontWeight(s.Bold), s.FontSize(16))
		ui.Badge("Beta").Tooltip("Beta 验证版")
		ui.Divider()
		profile := func() string {
			model := state.Get()
			switch {
			case model.Configured:
				if model.Profile.Name == "" {
					return model.Profile.Endpoint
				}
				return model.Profile.Name + "  ·  " + model.Profile.Endpoint
			case model.Discovering:
				return "正在发现本机 GAM…"
			default:
				return "尚未连接"
			}
		}
		ui.Text(profile).Style(oneLine, s.Width(0), s.Grow(1), s.TextColor(s.Palette.TextMuted)).Tooltip(profile)
		ui.Toolbar(func() {
			ui.Button("设置连接").OnClick(func() { page.Set("connections") })
			ui.Button("刷新").Disabled(func() bool { return !state.Get().Configured || state.Get().Refreshing }).OnClick(refresh).
				Tooltip("刷新状态与机器列表 (Ctrl+R)").Style(s.TextColor(s.Palette.Accent), s.FontWeight(s.Semibold), s.Background(s.Palette.Accent.Alpha(0.1)))
			ui.Button("断开").Disabled(func() bool { return !state.Get().Configured }).OnClick(disconnect)
		}).Label("工作台工具栏").Style(s.Padding(0), s.Shrink(0))
	})
}

func refreshMode(seconds int) string {
	if seconds == 0 {
		return "仅手动刷新"
	}
	return fmt.Sprintf("每 %d 秒刷新", seconds)
}

func stateColor(state app.State) s.Color {
	switch state {
	case app.Running, app.Connected:
		return s.Palette.Success
	case app.Failed, app.Unavailable:
		return s.Palette.Danger
	case app.Starting, app.Connecting, app.Stopped, app.Disconnected:
		return s.Palette.Warning
	default:
		return s.Palette.TextMuted
	}
}

func statusDot(color func() s.Color) {
	ui.Box().Style(s.Width(8), s.Height(8), s.Radius(4), s.Shrink(0), s.Background(color))
}

func statusBar(state *ui.Signal[app.Snapshot]) {
	ui.Row().Style(s.Width(s.Fill), s.Shrink(0), s.Padding(8, 16), s.Align(s.Center), s.Gap(18), s.Background(s.Palette.Surface), s.BorderWidth(1, 0, 0, 0), s.BorderColor(s.Palette.Border)).Children(func() {
		indicator := func(name string, read func() app.State) {
			ui.Row().Style(s.Gap(6), s.Align(s.Center)).Children(func() {
				statusDot(func() s.Color { return stateColor(read()) })
				ui.Text(func() string { return name + "：" + stateLabel(read()) }).Style(muted)
			})
		}
		indicator("服务", func() app.State { return state.Get().Status.Service })
		indicator("本地 API", func() app.State { return state.Get().Status.LocalAPI })
		indicator("隧道", func() app.State { return state.Get().Status.Tunnel })
		ui.Spacer()
		ui.Show(func() bool { return state.Get().Configured }, func() {
			ui.Text(func() string { return refreshMode(state.Get().RefreshSeconds) }).Style(muted)
		})
		ui.Text(func() string {
			if state.Get().Refreshing {
				return "正在刷新…"
			}
			return "检查时间：" + timestamp(state.Get().Status.CheckedAt)
		}).Style(muted)
	})
}

func connectionGuide(state *ui.Signal[app.Snapshot], page *ui.Signal[string], actions Actions) {
	where := "在含有 gam 的目录打开终端"
	command := `./gam connect --local-only --workspace '/path/to/workspace'`
	if runtime.GOOS == "windows" {
		where = "在解压目录打开 PowerShell"
		command = `.\gam.exe connect --local-only --workspace 'D:\trusted-workspace'`
	}
	ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.Align(s.Center), s.Justify(s.Center), s.Padding(24)).Children(func() {
		ui.Column().Style(cardStyle, s.Width(s.Fill), s.MaxWidth(560), s.Padding(22), s.Gap(14), s.Align(s.Center)).Children(func() {
			ui.Row().Style(s.Align(s.Center), s.Gap(8)).Children(func() {
				ui.Icon(connectionIcon).Style(s.Width(26), s.Height(26), s.TextColor(s.Palette.Accent))
				ui.Text(func() string {
					if state.Get().Discovering {
						return "正在查找本机 GAM…"
					}
					return "尚未连接 GAM"
				}).Style(heading)
			})
			ui.Text(func() string {
				if message := state.Get().DiscoveryMessage; message != "" {
					return message
				}
				return "如果本机服务已在运行，可直接重新发现并连接。"
			}).Role(ui.RoleStatus).Style(s.TextColor(s.Palette.TextMuted), s.BreakAll(true))
			ui.Row().Style(s.Gap(10)).Children(func() {
				ui.PrimaryButton("重新发现本机 GAM").Disabled(func() bool { return state.Get().Discovering }).OnClick(actions.RediscoverLocal)
				ui.Button("打开连接设置").OnClick(func() { page.Set("connections") })
			})
			ui.Column().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
				ui.Text("启动本机 GAM").Style(s.FontWeight(s.Semibold))
				ui.Text(where + "，将示例路径替换为已有的可信工作区路径。")
				ui.Text(command).Style(s.Width(s.Fill), s.Font("monospace"), s.FontSize(12), s.BreakAll(true), s.Padding(10), s.Background(s.Palette.Background), s.Radius(6)).Selectable()
				ui.Text("运行后请保持命令窗口打开，再点“重新发现本机 GAM”。")
				ui.Text("若指定了 --state-dir，请在“连接”页选择同一目录。远程请用 HTTPS 地址和令牌手动连接。").Style(muted)
			})
		})
	})
}
