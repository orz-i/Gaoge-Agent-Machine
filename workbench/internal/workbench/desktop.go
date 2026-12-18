package workbench

import (
	"context"
	"fmt"
	"image"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

// Keep the form mounted through unrelated machine polls. A desktop request
// replaces the entire form, including the password editor and its undo state.
type desktopViewKey struct {
	target     app.Target
	generation uint64
	frame      uint64
	eligible   bool
	busy       bool
	observed   time.Time
	previewing bool
	hidden     bool
}

func desktopView(w *workflowUI) {
	ui.OnCleanup(w.actions.HideDesktop)
	hidden := ui.Current().WindowHidden()
	ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
		ui.Column().Style(panel).Children(func() {
			ui.Text("桌面会话").Style(heading)
			ui.DynamicOn(func() desktopViewKey {
				m := w.state.Get()
				d := m.Desktop
				key := desktopViewKey{target: m.Target(), eligible: m.DesktopEligible(), previewing: d.Previewing, hidden: hidden.Get()}
				if !d.Previewing {
					key.generation, key.busy, key.observed = d.Generation, d.Action.Busy, d.ObservedAt
					key.frame = d.FrameVersion
				}
				return key
			}, func(key desktopViewKey) {
				if key.hidden {
					w.actions.HideDesktop()
					return
				}
				if !key.eligible {
					ui.Text("请在“环境”页选择一台运行中的机器，再来这里查询桌面能力。")
					return
				}
				ui.Text("当前机器：" + key.target.MachineID)
				actionStatus(func() app.ActionState { return w.state.Get().Desktop.Action })
				if key.previewing {
					desktopLive(w, key.target)
					return
				}
				if key.busy {
					return
				}
				// The shared dialog outlives this form unless we dismiss it here.
				ui.OnCleanup(w.dismissConfirmation)
				d := w.state.Peek().Desktop
				cmd := app.DesktopCommand{Target: key.target, Generation: key.generation}
				if d.Active.ID == "" {
					desktopDiscovery(w, d, cmd)
				} else {
					desktopSession(w, d, cmd)
				}
			})
		})
	})
}

func desktopButton(w *workflowUI, label, kind string, cmd app.DesktopCommand) {
	cmd.Kind = kind
	ui.Button(label).OnClick(func() { w.result(w.actions.ManageDesktop(cmd, "")) })
}

func desktopDiscovery(w *workflowUI, d app.DesktopState, cmd app.DesktopCommand) {
	desktopButton(w, "查询能力和会话", "discover", cmd)
	if !d.Loaded {
		ui.Text("查询只读取所选机器的报告。创建、列窗和整屏预览均需单独操作。").Style(muted)
		return
	}
	ui.Text(fmt.Sprintf("已协商会话 · %d", len(d.Sessions))).Style(s.FontWeight(s.Bold))
	if len(d.Sessions) != 0 {
		ui.Text("列表仅供查看。可操作的会话须由本工作台创建并核验。").Style(muted)
		for _, session := range d.Sessions {
			desktopDetails(session)
		}
	}
	if len(d.Capabilities) == 0 {
		ui.Text("未发现可协商的桌面策略。请核对服务版本、授权和目标环境。")
		return
	}
	display := ui.NewSignal("")
	if len(d.Displays) > 0 {
		ui.Text("交互桌面 · 请先选择显示器").Style(s.FontWeight(s.Bold))
		for i, screen := range d.Displays {
			ui.Row().Style(s.Width(s.Fill), s.Gap(10)).Children(func() {
				ui.Button(fmt.Sprintf("选择显示 %d", i+1)).OnClick(func() { display.Set(screen.ID) })
				ui.Text(displayText(screen)).Style(s.Grow(1), s.MinWidth(0))
			})
		}
		ui.Text(func() string { return "已选显示 ID：" + value(display.Get()) }).Style(muted)
	}
	ui.Text("可协商策略").Style(s.FontWeight(s.Bold))
	for i, offer := range d.Capabilities {
		cmd.Offer = i
		desktopOffer(w, cmd, offer, display)
	}
}

func displayText(d v1.DesktopDisplay) string {
	label := fmt.Sprintf("%s · %s · %d×%d · 原点 (%d, %d)", d.ID, value(d.Name), d.Width, d.Height, d.X, d.Y)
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

func policyText(p v1.DesktopProfile) (string, string) {
	switch p.InputPolicy {
	case v1.DesktopPolicyReadOnly:
		return "只读", "只观察所选显示，不输入、不换权。"
	case v1.DesktopPolicyIsolated:
		return "私有应用", "在独立的 800×600 显示中新开应用 " + p.AppID + "。切换机器或连接、断开或退出工作台会关闭应用。"
	case v1.DesktopPolicyTargeted:
		return "定向控件", "原桌面上的应用可能自行激活或弹窗。"
	case v1.DesktopPolicyShared:
		return "共享输入", "与用户共享键盘和指针，操作可能干扰用户。"
	}
	return "未知策略", ""
}

func profileText(p v1.DesktopProfile) string {
	label := p.Target + " / " + p.InputPolicy
	if p.AppID != "" {
		label += " · " + p.AppID
	}
	actions := make([]string, 0, len(p.Actions))
	for _, a := range p.Actions {
		label := a.Kind
		for _, arg := range []string{a.CoordSpace, a.Button, a.Key, a.Mode} {
			if arg != "" {
				label += " " + arg
			}
		}
		actions = append(actions, label)
	}
	return label + "\n观察：" + strings.Join(p.Observations, "、") + "\n动作：" + value(strings.Join(actions, "、"))
}

func desktopOffer(w *workflowUI, cmd app.DesktopCommand, p v1.DesktopProfile, display *ui.Signal[string]) {
	name, impact := policyText(p)
	ui.Column().Style(s.Width(s.Fill), s.Padding(12), s.Gap(6), s.Background(s.Palette.Surface)).Children(func() {
		ui.Text(name + " · " + impact)
		ui.Text(profileText(p)).Style(muted)
		ui.Button("协商" + name + "…").Disabled(func() bool {
			return p.Target == v1.DesktopTargetInteractive && display.Get() == ""
		}).OnClick(func() {
			open := cmd
			open.Kind = "open"
			detail := "机器：" + cmd.Target.MachineID + "\n" + impact
			if p.Target == v1.DesktopTargetInteractive {
				open.DisplayID = display.Peek()
				detail += "\n显示 ID：" + open.DisplayID
			}
			w.confirm("创建"+name+"会话", detail+"\n"+profileText(p), func() error {
				return w.actions.ManageDesktop(open, "")
			})
		})
	})
}

func sessionControlSummary(owner string, epoch uint64, needsObservation, locked bool, lockedText string) string {
	control := "只读 · 无控制权"
	if epoch != 0 {
		control = fmt.Sprintf("控制者 %s · 代次 %d", owner, epoch)
		if needsObservation {
			control += " · 需重新观察"
		} else {
			control += " · 已观察"
		}
	}
	if locked {
		control += " · " + lockedText
	}
	return control
}

func desktopDetails(info app.DesktopInfo) {
	control := sessionControlSummary(info.Owner, info.Epoch, info.NeedsObservation, info.Locked, "桌面已锁定")
	ui.Text("会话 ID：" + info.ID + " · " + control)
	ui.Text(fmt.Sprintf("显示 %s · %d×%d · 到期 %s", info.DisplayID, info.Width, info.Height, timestamp(info.Expires))).Style(muted)
	ui.Text(profileText(info.Bound)).Style(muted)
}

func desktopSession(w *workflowUI, d app.DesktopState, cmd app.DesktopCommand) {
	desktopDetails(d.Active)
	ui.Row().Style(s.Gap(8)).Children(func() {
		desktopButton(w, "刷新会话状态", "refresh", cmd)
		if d.NeedsRefresh {
			desktopButton(w, "停止管理此会话", "forget", cmd)
			return
		}
		ui.Button("关闭会话…").OnClick(func() {
			closeCmd := cmd
			closeCmd.Kind = "close"
			w.confirm("关闭桌面会话", "机器 "+cmd.Target.MachineID+" · 会话 "+d.Active.ID+"。私有应用将退出，未保存的内容可能丢失。", func() error {
				return w.actions.ManageDesktop(closeCmd, "")
			})
		})
	})
	if d.NeedsRefresh {
		ui.Text("以上为上次确认的状态。请先刷新。停止管理后，远端会话可能继续运行，工作台只能查询其状态。")
		return
	}
	if d.CanTransfer("manual") {
		desktopControl(w, d, cmd)
	}
	if !d.CanObserve() {
		ui.Text("本工作台没有当前代次的控制权。需由操作者重新授权手动接管。")
		return
	}
	ui.Row().Style(s.Gap(8)).Children(func() {
		if d.Active.Bound.Observes(v1.DesktopObservationWindows) {
			desktopButton(w, "列出窗口", v1.DesktopObservationWindows, cmd)
		}
		if d.Active.Bound.Observes(v1.DesktopObservationScreenshot) {
			desktopButton(w, "预览整屏一帧", v1.DesktopObservationScreenshot, cmd)
		}
		if d.CanPreview() {
			desktopButton(w, "开始连续预览", "preview", cmd)
		}
		if !d.ObservedAt.IsZero() {
			ui.Button("清除预览").OnClick(w.actions.HideDesktop)
		}
	})
	desktopPreview(w, d, cmd)
}

func controlTransferForm(w *workflowUI, machineID, sessionID string, epoch uint64, canAgent bool, hint string, submit func(owner, signature string) error) {
	owner := ui.NewSignal("")
	ui.Row().Style(s.Gap(8)).Children(func() {
		ui.Button("手动接管…").OnClick(func() { owner.Set("manual") })
		if canAgent {
			ui.Button("交还 Agent…").OnClick(func() { owner.Set("agent") })
		}
		ui.Text(hint).Style(muted, s.Grow(1), s.MinWidth(0))
	})
	ui.DynamicOn(owner.Get, func(to string) {
		if to == "" {
			return
		}
		ui.Text(fmt.Sprintf("签名目标：机器 %s · 会话 %s · owner=%s · 当前代次 %d", machineID, sessionID, to, epoch))
		auth := ui.NewSignal("")
		ui.OnCleanup(func() { auth.Set("") })
		ui.Row().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
			ui.TextInput(auth).Password(true).MaxLength(128).Placeholder("仅粘贴本次签名，请勿输入私钥").Label("换权签名").Style(s.Grow(1), s.MinWidth(0))
			ui.Button("取消换权").OnClick(func() { owner.Set("") })
			ui.Button("提交换权").Disabled(func() bool { return auth.Get() == "" }).OnClick(func() {
				signature := auth.Peek()
				owner.Set("")
				w.result(submit(to, signature))
			})
		})
	})
}

func desktopControl(w *workflowUI, d app.DesktopState, cmd app.DesktopCommand) {
	controlTransferForm(w, cmd.Target.MachineID, d.Active.ID, d.Active.Epoch, d.CanTransfer("agent"), "换权需要外部签名。仅私有应用支持手动提交动作。", func(to, signature string) error {
		transfer := cmd
		transfer.Kind = to
		return w.actions.ManageDesktop(transfer, signature)
	})
}

// Only schedule the next GET after the UI has received the preceding frame.
// A slow connection never queues frames. Navigating away cancels the timer
// and any pending read. Live frames carry no input authority. Manual input
// always starts with a new single capture after stopping.
func desktopLive(w *workflowUI, target app.Target) {
	ui.Button("停止并清除预览").OnClick(w.actions.HideDesktop)
	ui.Text("连续预览仅供查看。停止后请单独取帧操作。").Style(muted)
	ui.DynamicOn(func() uint64 { return w.state.Get().Desktop.FrameVersion }, func(version uint64) {
		d := w.state.Peek().Desktop
		if !d.Previewing || version == 0 || d.Frame == nil {
			return
		}
		ui.Text(fmt.Sprintf("第 %d 帧 · %s", version, timestamp(d.ObservedAt))).Style(muted)
		desktopBitmap(d, "连续预览画面")
		cmd := app.DesktopCommand{Target: target, Generation: d.Generation, FrameVersion: version, Kind: "preview"}
		ui.OnCleanup(ui.Current().After(time.Second, func() {
			w.result(w.actions.ManageDesktop(cmd, ""))
		}))
	})
}

func asyncBitmap(frame image.Image, label string, height float32) {
	bitmap := ui.NewAsync(nil, func(context.Context, int) (ui.ImageSource, error) {
		return ui.NewBitmap(frame), nil
	})
	ui.Image(bitmap).Label(label).Style(s.Width(s.Fill), s.Height(height))
}

func desktopBitmap(d app.DesktopState, label string) {
	asyncBitmap(d.Frame, label, 420)
}

func desktopPreview(w *workflowUI, d app.DesktopState, cmd app.DesktopCommand) {
	if d.ObservedAt.IsZero() {
		return
	}
	ui.Text("单次观察 · " + timestamp(d.ObservedAt)).Style(muted)
	if d.Frame != nil {
		if d.CanApply() {
			cmd.FrameVersion = d.FrameVersion
			desktopManual(w, d, cmd)
		} else {
			desktopBitmap(d, "桌面单帧预览")
		}
		return
	}
	if d.TreeWindow != "" {
		ui.Text("窗口控件 · " + d.TreeWindow)
		for _, line := range d.Elements {
			ui.Text(line)
		}
	}
	for _, window := range d.Windows {
		ui.Row().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
			if d.Active.Bound.Observes(v1.DesktopObservationTree) && window.ID != "" {
				read := cmd
				read.WindowID = window.ID
				desktopButton(w, "读取控件树", v1.DesktopObservationTree, read)
			}
			ui.Text(value(window.ID)+" · "+value(window.Process)+" · "+value(window.Title)).Style(s.Grow(1), s.MinWidth(0))
		})
	}
}
