package workbench

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

func mobileView(w *workflowUI) {
	ui.OnCleanup(w.actions.HideMobile)
	hidden := ui.Current().WindowHidden()
	ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		ui.Column().Style(panel, s.Gap(12)).Children(func() {
			ui.Text("移动端会话").Style(heading)
			ui.DynamicOn(func() desktopViewKey {
				snap := w.state.Get()
				m := snap.Mobile
				key := desktopViewKey{target: snap.Target(), eligible: snap.MobileEligible(), previewing: m.Previewing, hidden: hidden.Get()}
				if !m.Previewing {
					key.generation, key.busy, key.observed, key.frame = m.Generation, m.Action.Busy, m.ObservedAt, m.FrameVersion
				}
				return key
			}, func(key desktopViewKey) {
				if key.hidden {
					w.actions.HideMobile()
					return
				}
				if !key.eligible {
					ui.Text("请在“环境”页选择一台运行中的 Android 机器，再来这里查询移动端能力。").Style(muted)
					return
				}
				m := w.state.Peek().Mobile
				mobileHeader(key.target.MachineID, m)
				actionStatus(func() app.ActionState { return w.state.Get().Mobile.Action })
				if key.previewing {
					mobileLive(w, key.target)
					return
				}
				if key.busy {
					return
				}
				ui.OnCleanup(w.dismissConfirmation)
				cmd := app.MobileCommand{Target: key.target, Generation: key.generation}
				if m.Active.ID == "" {
					mobileDiscovery(w, m, cmd)
				} else {
					mobileSession(w, m, cmd)
				}
			})
		})
	})
}

func mobileButton(w *workflowUI, label, kind string, cmd app.MobileCommand) {
	cmd.Kind = kind
	ui.Button(label).OnClick(func() { w.result(w.actions.ManageMobile(cmd, "")) })
}

func mobileBanner(text string, tone s.Color, role ui.AccessRole) {
	ui.Text(text).Role(role).Style(
		s.Width(s.Fill), s.Padding(10, 12), s.Radius(8),
		s.Background(tone.Alpha(0.1)), s.BorderWidth(1), s.BorderColor(tone.Alpha(0.32)),
		s.TextColor(tone), s.BreakAll(true),
	)
}

func mobileHeader(machineID string, m app.MobileState) {
	ui.Column().Style(cardStyle, s.Width(s.Fill), s.Padding(12), s.Gap(6)).Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(8), s.Wrap(true)).Children(func() {
			title := "Android 设备 · " + machineID
			if m.Device != nil && m.Device.Model != "" {
				title = m.Device.Model + " · " + machineID
			}
			ui.Text(title).Style(s.FontWeight(s.Semibold), s.BreakAll(true)).Selectable()
			if m.Device != nil && m.Device.Transport != "" {
				ui.Badge(mobileTransportLabel(m.Device.Transport)).Style(s.Background(s.Palette.Accent.Alpha(0.12)), s.TextColor(s.Palette.Accent))
			}
			if m.Active.Bound.PrivilegeTier != "" {
				mobilePrivilegeBadge(m.Active.Bound.PrivilegeTier)
			}
			if m.Active.ID != "" {
				ui.Badge(fmt.Sprintf("%d°", m.Active.Rotation))
			}
		})
		if m.Device != nil {
			parts := []string{}
			if m.Device.OSVersion != "" {
				parts = append(parts, "Android "+m.Device.OSVersion)
			}
			if m.Device.SDKInt > 0 {
				parts = append(parts, fmt.Sprintf("API %d", m.Device.SDKInt))
			}
			if m.Device.SerialSuffix != "" {
				parts = append(parts, "序列尾号 "+m.Device.SerialSuffix)
			}
			if len(parts) > 0 {
				ui.Text(strings.Join(parts, " · ")).Style(muted)
			}
		}
	})
}

func mobilePrivilegeBadge(tier string) {
	tone := s.Palette.TextMuted
	switch tier {
	case v1.MobilePrivilegeRoot, v1.MobilePrivilegeDeviceOwner, v1.MobilePrivilegeSystemPrivileged:
		tone = s.Palette.Danger
	case v1.MobilePrivilegeADBShell:
		tone = s.Palette.Warning
	}
	ui.Badge(mobilePrivilegeLabel(tier)).Style(s.Background(tone.Alpha(0.12)), s.TextColor(tone))
}

func mobileTransportLabel(transport string) string {
	switch transport {
	case "usb":
		return "USB"
	case "tls_mdns":
		return "无线 TLS"
	case "emulator":
		return "模拟器"
	case "tcp":
		return "TCP"
	case v1.MobileTransportOnDevice:
		return "端侧 App"
	default:
		return value(transport)
	}
}

func mobilePrivilegeLabel(tier string) string {
	switch tier {
	case v1.MobilePrivilegeAppSandbox:
		return "L0 · 应用沙箱"
	case v1.MobilePrivilegeADBShell:
		return "L1 · ADB Shell"
	case v1.MobilePrivilegeDeviceOwner:
		return "L2 · Device Owner"
	case v1.MobilePrivilegeRoot:
		return "L3 · Root"
	case v1.MobilePrivilegeSystemPrivileged:
		return "L4 · 系统特权"
	default:
		return value(tier)
	}
}

func mobilePolicyText(p v1.MobileProfile) (string, string) {
	switch p.InputPolicy {
	case v1.MobilePolicyReadOnly:
		return "只读", "仅观察窗口、控件树或非受保护截屏，不输入、不换权。"
	case v1.MobilePolicyTargeted:
		return "定向控件", "仅允许通过无障碍控件树执行 invoke / set_value。"
	case v1.MobilePolicyShared:
		if p.Target == v1.MobileTargetManaged {
			return "虚拟显示（共享通道）", "创建独立 VirtualDisplay；音频、剪贴板与通知仍与设备共享。"
		}
		return "共享输入", "直接作用于当前交互屏幕，可能干扰正在使用的操作者。"
	case v1.MobilePolicyIsolated:
		return "独占虚拟显示", "仅限操作者声明独占的设备或虚拟机，需显式策略授权。"
	default:
		return "未知策略", ""
	}
}

func mobileProfileText(p v1.MobileProfile) string {
	header := p.Target + " / " + p.InputPolicy + " / " + p.PrivilegeTier
	actions := make([]string, 0, len(p.Actions))
	for _, a := range p.Actions {
		entry := a.Kind
		for _, arg := range []string{a.CoordSpace, a.Key, a.Mode, a.TextChannel, a.Namespace} {
			if arg != "" {
				entry += " " + arg
			}
		}
		actions = append(actions, entry)
	}
	lines := []string{
		header,
		"观察：" + value(strings.Join(p.Observations, "、")),
		"动作：" + value(strings.Join(actions, "、")),
	}
	if len(p.AllowedPackages) > 0 {
		lines = append(lines, "允许包名："+strings.Join(p.AllowedPackages, "、"))
	}
	return strings.Join(lines, "\n")
}

func mobileDisplayText(d v1.MobileDisplay) string {
	label := fmt.Sprintf("%s · %s · %d×%d · 旋转 %d°", d.ID, value(d.Name), d.Width, d.Height, d.Rotation)
	if d.Primary {
		label += " · 主屏"
	}
	if d.ScaleFactor > 0 {
		label += fmt.Sprintf(" · 缩放 %g×", d.ScaleFactor)
	}
	if d.DPI > 0 {
		label += fmt.Sprintf(" · %d DPI", d.DPI)
	}
	return label
}

func mobileDiscovery(w *workflowUI, m app.MobileState, cmd app.MobileCommand) {
	mobileButton(w, "查询能力和会话", "discover", cmd)
	if !m.Loaded {
		ui.Text("查询仅读取设备报告，不会自动截屏或创建会话。").Style(muted)
		return
	}
	ui.Text(fmt.Sprintf("已协商会话 · %d", len(m.Sessions))).Style(s.FontWeight(s.Bold))
	for _, session := range m.Sessions {
		mobileDetails(session)
	}
	if len(m.Capabilities) == 0 {
		ui.Text("未发现可协商的移动策略。请核对 --allow-android、私有策略授权及设备状态。").Style(muted)
		return
	}
	display := ui.NewSignal("")
	hasInteractive := slices.ContainsFunc(m.Capabilities, func(p v1.MobileProfile) bool { return p.Target == v1.MobileTargetInteractive })
	if hasInteractive && len(m.Displays) > 0 {
		ui.Text("交互屏幕 · 请先选择显示器").Style(s.FontWeight(s.Bold))
		for i, screen := range m.Displays {
			ui.Row().Style(s.Width(s.Fill), s.Gap(10), s.Align(s.Center)).Children(func() {
				ui.Button(fmt.Sprintf("选择显示 %d", i+1)).OnClick(func() { display.Set(screen.ID) })
				ui.Text(mobileDisplayText(screen)).Style(s.Grow(1), s.MinWidth(0))
			})
		}
		ui.Text(func() string { return "已选显示 ID：" + value(display.Get()) }).Style(muted)
	}
	widthSig, heightSig := ui.NewSignal("720"), ui.NewSignal("1280")
	hasManaged := slices.ContainsFunc(m.Capabilities, func(p v1.MobileProfile) bool { return p.Target == v1.MobileTargetManaged })
	if hasManaged {
		ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
			ui.Text("虚拟显示尺寸").Style(s.FontWeight(s.Semibold))
			ui.TextInput(widthSig).Placeholder("720").Label("虚拟显示宽度").Style(s.Width(84))
			ui.Text("×")
			ui.TextInput(heightSig).Placeholder("1280").Label("虚拟显示高度").Style(s.Width(84))
		})
	}
	ui.Text("可协商策略").Style(s.FontWeight(s.Bold))
	for i, offer := range m.Capabilities {
		cmd.Offer = i
		mobileOffer(w, cmd, offer, display, widthSig, heightSig)
	}
}

func mobileOffer(w *workflowUI, cmd app.MobileCommand, p v1.MobileProfile, display, widthSig, heightSig *ui.Signal[string]) {
	name, impact := mobilePolicyText(p)
	ui.Column().Style(cardStyle, s.Width(s.Fill), s.Padding(12), s.Gap(6)).Children(func() {
		ui.Row().Style(s.Gap(8), s.Align(s.Center), s.Wrap(true)).Children(func() {
			ui.Text(name).Style(s.FontWeight(s.Semibold))
			mobilePrivilegeBadge(p.PrivilegeTier)
			ui.Text(impact).Style(muted, s.Grow(1), s.MinWidth(0))
		})
		ui.Text(mobileProfileText(p)).Style(muted, s.BreakAll(true))
		ui.Button("协商" + name + "…").Disabled(func() bool {
			return p.Target == v1.MobileTargetInteractive && display.Get() == ""
		}).OnClick(func() {
			open := cmd
			open.Kind = "open"
			detail := "机器：" + cmd.Target.MachineID + "\n" + impact
			if p.Target == v1.MobileTargetInteractive {
				open.DisplayID = display.Peek()
				detail += "\n显示 ID：" + open.DisplayID
			} else {
				open.Width = parsePositiveOrDefault(widthSig.Peek(), 720)
				open.Height = parsePositiveOrDefault(heightSig.Peek(), 1280)
				detail += fmt.Sprintf("\n虚拟显示：%d×%d", open.Width, open.Height)
			}
			w.confirm("创建"+name+"会话", detail+"\n"+mobileProfileText(p), func() error {
				return w.actions.ManageMobile(open, "")
			})
		})
	})
}

func parsePositiveOrDefault(raw string, fallback int) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n <= 0 {
		return fallback
	}
	return n
}

func mobileDetails(info app.MobileInfo) {
	control := sessionControlSummary(info.Owner, info.Epoch, info.NeedsObservation, info.Locked, "设备已锁定")
	ui.Column().Style(cardStyle, s.Width(s.Fill), s.Padding(10), s.Gap(4)).Children(func() {
		ui.Text("会话 ID：" + info.ID + " · " + control).Style(s.BreakAll(true))
		meta := fmt.Sprintf("显示 %s · %d×%d · 旋转 %d° · 到期 %s", value(info.DisplayID), info.Width, info.Height, info.Rotation, timestamp(info.Expires))
		if info.ActivePackage != "" {
			meta += " · 当前应用 " + info.ActivePackage
		}
		ui.Text(meta).Style(muted, s.BreakAll(true))
		ui.Text(mobileProfileText(info.Bound)).Style(muted, s.BreakAll(true))
	})
}

func mobileSession(w *workflowUI, m app.MobileState, cmd app.MobileCommand) {
	if m.IsPrivileged() {
		ui.Row().Style(
			s.Width(s.Fill), s.Align(s.Center), s.Gap(10), s.Padding(10, 12), s.Radius(8),
			s.Background(s.Palette.Danger.Alpha(0.1)), s.BorderWidth(1), s.BorderColor(s.Palette.Danger.Alpha(0.38)),
		).Children(func() {
			ui.Text("高权限会话（"+mobilePrivilegeLabel(m.Active.Bound.PrivilegeTier)+"）：具备停止应用、清除数据或写入系统设置等高风险能力，请谨慎核对每一步操作。").
				Role(ui.RoleAlert).Style(s.TextColor(s.Palette.Danger), s.FontWeight(s.Semibold), s.Grow(1), s.MinWidth(0), s.BreakAll(true))
			ui.Button("立即停写并关闭").Style(s.Background(s.Palette.Danger), s.TextColor(s.Palette.Background), s.FontWeight(s.Semibold)).OnClick(func() {
				stop := cmd
				stop.Kind = "close"
				w.result(w.actions.ManageMobile(stop, ""))
			})
		})
	}
	if len(m.Active.SharedChannels) > 0 {
		mobileBanner("共享通道提示：此虚拟显示会话仍与宿主设备共享 "+strings.Join(m.Active.SharedChannels, "、")+" 通道，并非完全硬件隔离。", s.Palette.Warning, ui.RoleStatus)
	}
	mobileDetails(m.Active)
	ui.Row().Style(s.Gap(8), s.Wrap(true)).Children(func() {
		mobileButton(w, "刷新会话状态", "refresh", cmd)
		if m.NeedsRefresh {
			mobileButton(w, "停止管理此会话", "forget", cmd)
			return
		}
		ui.Button("关闭会话…").OnClick(func() {
			closeCmd := cmd
			closeCmd.Kind = "close"
			w.confirm("关闭移动端会话", "机器 "+cmd.Target.MachineID+" · 会话 "+m.Active.ID+"。将结束当前移动会话并回收控制权与转发资源。", func() error {
				return w.actions.ManageMobile(closeCmd, "")
			})
		})
	})
	if m.NeedsRefresh {
		mobileBanner("以上为上次确认的状态，请先点击“刷新会话状态”。停止管理后远端会话可能继续运行至到期。", s.Palette.Warning, ui.RoleStatus)
		return
	}
	if m.CanTransfer("manual") {
		controlTransferForm(w, cmd.Target.MachineID, m.Active.ID, m.Active.Epoch, m.CanTransfer("agent"),
			"换权需要外部 Ed25519 签名（域 gam.mobile.control.v1，可用 client.SignMobileControl 生成）。",
			func(to, signature string) error {
				transfer := cmd
				transfer.Kind = to
				return w.actions.ManageMobile(transfer, signature)
			})
	}
	mobileSessionOverlays(m)
	if !m.CanObserve() {
		ui.Text("当前无法观察：请确认设备已解锁并持有当前代次的控制权（或重新授权手动接管）。").Style(muted)
		return
	}
	ui.Row().Style(s.Gap(8), s.Wrap(true)).Children(func() {
		if m.Active.Bound.Observes(v1.MobileObservationWindows) {
			mobileButton(w, "列出窗口", v1.MobileObservationWindows, cmd)
		}
		if m.Active.Bound.Observes(v1.MobileObservationScreenshot) {
			mobileButton(w, "预览整屏一帧", v1.MobileObservationScreenshot, cmd)
		}
		if m.CanPreview() {
			mobileButton(w, "开始连续预览", "preview", cmd)
		}
		if !m.ObservedAt.IsZero() {
			ui.Button("清除预览").OnClick(w.actions.HideMobile)
		}
	})
	mobilePreview(w, m, cmd)
}

func mobileSessionOverlays(m app.MobileState) {
	if m.SecureBlocked {
		mobileBanner("受保护窗口（FLAG_SECURE）：当前画面禁止截屏，已清除预览帧。请切换至非受保护界面后重新取帧。", s.Palette.Danger, ui.RoleAlert)
	}
	if m.Active.Locked {
		mobileBanner("设备已锁定：请在设备上手动解锁后点击“刷新会话状态”。", s.Palette.Warning, ui.RoleStatus)
	}
	if m.OrientationChanged {
		mobileBanner("屏幕方向或尺寸已变化：旧观察已失效，请重新取帧或读取窗口。", s.Palette.Warning, ui.RoleAlert)
	}
}

func mobileLive(w *workflowUI, target app.Target) {
	ui.Button("停止并清除预览").OnClick(w.actions.HideMobile)
	ui.Text("连续预览仅供查看，不携带输入授权。停止后请另取单帧再操作。").Style(muted)
	ui.DynamicOn(func() uint64 { return w.state.Get().Mobile.FrameVersion }, func(version uint64) {
		m := w.state.Peek().Mobile
		if !m.Previewing || version == 0 || m.Frame == nil {
			return
		}
		ui.Text(fmt.Sprintf("第 %d 帧 · 旋转 %d° · %s", version, m.Active.Rotation, timestamp(m.ObservedAt))).Style(muted)
		asyncBitmap(m.Frame, "移动端连续预览画面", mobileFrameHeight(m.Frame))
		cmd := app.MobileCommand{Target: target, Generation: m.Generation, FrameVersion: version, Kind: "preview"}
		ui.OnCleanup(ui.Current().After(time.Second, func() {
			w.result(w.actions.ManageMobile(cmd, ""))
		}))
	})
}

func mobilePreview(w *workflowUI, m app.MobileState, cmd app.MobileCommand) {
	if m.ObservedAt.IsZero() {
		return
	}
	ui.Text(fmt.Sprintf("单次观察 · 旋转 %d° · %s", m.Active.Rotation, timestamp(m.ObservedAt))).Style(muted)
	if m.Frame != nil {
		if m.CanApply() {
			cmd.FrameVersion = m.FrameVersion
			mobileManual(w, m, cmd)
		} else {
			asyncBitmap(m.Frame, "移动端单帧预览", mobileFrameHeight(m.Frame))
		}
		return
	}
	if m.TreeWindow != "" {
		mobileTreeView(w, m, cmd)
	}
	for _, win := range m.Windows {
		ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center)).Children(func() {
			if m.Active.Bound.Observes(v1.MobileObservationTree) && win.ID != "" {
				read := cmd
				read.WindowID = win.ID
				mobileButton(w, "读取控件树", v1.MobileObservationTree, read)
			}
			line := value(win.ID) + " · " + value(win.Package) + " · " + value(win.Title)
			if win.Active {
				line += " [活动]"
			}
			if win.Focused {
				line += " [焦点]"
			}
			ui.Text(line).Style(s.Grow(1), s.MinWidth(0), s.BreakAll(true))
		})
	}
}

func mobileTreeView(w *workflowUI, m app.MobileState, cmd app.MobileCommand) {
	ui.Text(fmt.Sprintf("窗口控件 · %s（%d 项）", m.TreeWindow, len(m.Elements))).Style(s.FontWeight(s.Semibold))
	canInvoke := m.CanApply() && slices.Contains(m.Active.Bound.Actions, v1.MobileActionSpec{Kind: "invoke", Mode: "accessibility"})
	canSet := m.CanApply() && slices.Contains(m.Active.Bound.Actions, v1.MobileActionSpec{Kind: "set_value", Mode: "accessibility"})
	for _, el := range m.Elements {
		mobileElementRow(w, el, m.TreeWindow, cmd, canInvoke, canSet)
	}
}

func mobileElementRow(w *workflowUI, el app.MobileElement, windowID string, cmd app.MobileCommand, canInvoke, canSet bool) {
	indent := strings.Repeat("  ", min(max(el.Depth, 0), 8))
	desc := el.Name
	if el.Password {
		desc = "[密码内容已隐藏]"
	} else if el.ContentDesc != "" && el.ContentDesc != el.Name {
		if desc != "" {
			desc += " · "
		}
		desc += el.ContentDesc
	}
	label := fmt.Sprintf("%s%s %s", indent, value(el.Role), value(desc))
	ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center), s.Wrap(true)).Children(func() {
		ui.Text(label).Style(s.Font("monospace"), s.FontSize(12), s.Grow(1), s.MinWidth(0), s.BreakAll(true))
		targetWin := el.WindowID
		if targetWin == "" {
			targetWin = windowID
		}
		if canInvoke && el.Ref != "" && (el.Clickable || slices.Contains(el.Actions, "invoke")) {
			ui.Button("点击控件").OnClick(func() {
				w.result(w.actions.ApplyMobile(cmd, app.MobileInput{Kind: "invoke", WindowID: targetWin, Ref: el.Ref}))
			})
		}
		if canSet && el.Ref != "" && (el.Editable || slices.Contains(el.Actions, "set_value")) {
			val := ui.NewSignal("")
			ui.OnCleanup(func() { val.Set("") })
			ui.TextInput(val).Password(true).Placeholder("控件值").Label("控件值 " + el.Ref).Style(s.Width(140))
			ui.Button("设值").Disabled(func() bool { return val.Get() == "" }).OnClick(func() {
				text := val.Peek()
				val.Set("")
				w.result(w.actions.ApplyMobile(cmd, app.MobileInput{Kind: "set_value", WindowID: targetWin, Ref: el.Ref, Text: text}))
			})
		}
	})
}
