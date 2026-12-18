package workbench

import (
	"fmt"
	"image"
	"math"
	"slices"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

const mobileDragThresholdPx = 12

func mobileFrameHeight(frame image.Image) float32 {
	if frame != nil && frame.Bounds().Dy() >= frame.Bounds().Dx() {
		return 520
	}
	return 360
}

func mobileManual(w *workflowUI, m app.MobileState, cmd app.MobileCommand) {
	ui.Text(fmt.Sprintf("手动操作 · 第 %d 帧 · 每次发送后请重新取帧", cmd.FrameVersion)).Style(s.FontWeight(s.Semibold))
	send := func(input app.MobileInput) { w.result(w.actions.ApplyMobile(cmd, input)) }
	actions := m.Active.Bound.Actions
	canTap := slices.Contains(actions, v1.MobileActionSpec{Kind: "tap", CoordSpace: "frame"})
	canLongPress := slices.Contains(actions, v1.MobileActionSpec{Kind: "long_press", CoordSpace: "frame"})
	canSwipe := slices.Contains(actions, v1.MobileActionSpec{Kind: "swipe", CoordSpace: "frame"})
	if canTap || canLongPress || canSwipe {
		mobilePicker(m.Frame, send, canTap, canLongPress, canSwipe)
	} else {
		ui.Image(ui.NewBitmap(m.Frame)).Label("移动端单帧预览").Style(s.Width(s.Fill), s.Height(mobileFrameHeight(m.Frame)))
	}
	mobileQuickKeys(actions, send)
	channels := mobileCollectSpecValues(actions, "type", func(a v1.MobileActionSpec) string { return a.TextChannel })
	if len(channels) > 0 {
		mobileTextInput(channels, send)
	}
	canLaunch := slices.Contains(actions, v1.MobileActionSpec{Kind: "launch_app"})
	canStop := slices.Contains(actions, v1.MobileActionSpec{Kind: "stop_app"})
	canClear := slices.Contains(actions, v1.MobileActionSpec{Kind: "pm_clear"})
	if canLaunch || canStop || canClear {
		mobileAppActions(w, m, send, canLaunch, canStop, canClear)
	}
	namespaces := mobileCollectSpecValues(actions, "settings_put", func(a v1.MobileActionSpec) string { return a.Namespace })
	if len(namespaces) > 0 {
		mobileSettingsPut(w, namespaces, send)
	}
}

func mobileCollectSpecValues(actions []v1.MobileActionSpec, kind string, pick func(v1.MobileActionSpec) string) []string {
	var out []string
	for _, spec := range actions {
		if spec.Kind != kind {
			continue
		}
		if v := pick(spec); v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

func parseFrameCoord(xSig, ySig *ui.Signal[string], bounds image.Rectangle) *image.Point {
	xp, xerr := strconv.Atoi(strings.TrimSpace(xSig.Get()))
	yp, yerr := strconv.Atoi(strings.TrimSpace(ySig.Get()))
	pt := image.Pt(xp, yp)
	if xerr != nil || yerr != nil || !pt.In(bounds) {
		return nil
	}
	return &pt
}

type mobileDragState struct {
	box, fitted  ui.Rect
	pressLogical ui.Point
	pressPixel   image.Point
	pressing     bool
}

func (d *mobileDragState) handle(ev ui.PointerEvent, bounds ui.Rect, size image.Point, canSwipe bool, startX, startY, endX, endY *ui.Signal[string]) {
	if ev.Button != 0 {
		return
	}
	if bounds.W != d.box.W || bounds.H != d.box.H {
		d.pressing = false
		return
	}
	switch ev.Kind {
	case ui.PointerPress:
		pt, ok := desktopPixel(d.fitted, d.box.X+ev.X, d.box.Y+ev.Y, size)
		if !ok {
			d.pressing = false
			startX.Set("")
			startY.Set("")
			endX.Set("")
			endY.Set("")
			return
		}
		d.pressing = true
		d.pressLogical = ui.Point{X: ev.X, Y: ev.Y}
		d.pressPixel = pt
	case ui.PointerRelease:
		if !d.pressing {
			return
		}
		d.pressing = false
		pt, ok := desktopPixel(d.fitted, d.box.X+ev.X, d.box.Y+ev.Y, size)
		dist := math.Hypot(float64(ev.X-d.pressLogical.X), float64(ev.Y-d.pressLogical.Y))
		startX.Set(strconv.Itoa(d.pressPixel.X))
		startY.Set(strconv.Itoa(d.pressPixel.Y))
		if ok && canSwipe && dist > mobileDragThresholdPx {
			endX.Set(strconv.Itoa(pt.X))
			endY.Set(strconv.Itoa(pt.Y))
			return
		}
		endX.Set("")
		endY.Set("")
	case ui.PointerCancel:
		d.pressing = false
	}
}

func mobilePicker(frame image.Image, send func(app.MobileInput), canTap, canLongPress, canSwipe bool) {
	bitmap := ui.NewBitmap(frame)
	bounds := frame.Bounds()
	size := bounds.Size()
	startX, startY := ui.NewSignal(""), ui.NewSignal("")
	endX, endY := ui.NewSignal(""), ui.NewSignal("")
	var drag mobileDragState

	preview := ui.Box().Role(ui.RoleImage).Label("移动端单帧预览").Style(s.Width(s.Fill), s.Height(mobileFrameHeight(frame)))
	preview.Draw(func(p *ui.Painter, r ui.Rect) {
		drag.box, drag.fitted = r, desktopFit(r, p.Scale(), size)
		p.Image(bitmap, drag.fitted, ui.FillBox)
	}).OnPointer(func(ev ui.PointerEvent) {
		drag.handle(ev, preview.Bounds(), size, canSwipe, startX, startY, endX, endY)
	})

	ui.Text(fmt.Sprintf("点击画面填入点按坐标，拖动（> %dpx）填入滑动起止坐标，范围 X 0–%d，Y 0–%d。确认后再点发送。", mobileDragThresholdPx, size.X-1, size.Y-1)).Style(muted)
	ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center), s.Wrap(true)).Children(func() {
		ui.Text("起点 X")
		ui.TextInput(startX).Placeholder("X").Label("起点 X").Style(s.Width(76))
		ui.Text("Y")
		ui.TextInput(startY).Placeholder("Y").Label("起点 Y").Style(s.Width(76))
		if canTap {
			ui.Button("发送点按").Disabled(func() bool { return parseFrameCoord(startX, startY, bounds) == nil }).OnClick(func() {
				if pt := parseFrameCoord(startX, startY, bounds); pt != nil {
					send(app.MobileInput{Kind: "tap", Pixel: pt})
				}
			})
		}
		if canLongPress {
			ui.Button("发送长按 (600ms)").Disabled(func() bool { return parseFrameCoord(startX, startY, bounds) == nil }).OnClick(func() {
				if pt := parseFrameCoord(startX, startY, bounds); pt != nil {
					send(app.MobileInput{Kind: "long_press", Pixel: pt, DurationMS: 600})
				}
			})
		}
	})
	if canSwipe {
		ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center), s.Wrap(true)).Children(func() {
			ui.Text("终点 X")
			ui.TextInput(endX).Placeholder("endX").Label("终点 X").Style(s.Width(76))
			ui.Text("Y")
			ui.TextInput(endY).Placeholder("endY").Label("终点 Y").Style(s.Width(76))
			ui.Button("发送滑动 (300ms)").Disabled(func() bool {
				return parseFrameCoord(startX, startY, bounds) == nil || parseFrameCoord(endX, endY, bounds) == nil
			}).OnClick(func() {
				from := parseFrameCoord(startX, startY, bounds)
				to := parseFrameCoord(endX, endY, bounds)
				if from != nil && to != nil {
					send(app.MobileInput{Kind: "swipe", Pixel: from, EndPixel: to, DurationMS: 300})
				}
			})
		})
	}
}

var mobileQuickKeyDefs = [...]struct{ key, label string }{
	{"back", "返回"},
	{"home", "主页"},
	{"recents", "最近"},
	{"wake", "唤醒"},
	{"enter", "回车"},
	{"delete", "退格"},
	{"volume_up", "音量+"},
	{"volume_down", "音量-"},
}

func mobileQuickKeys(actions []v1.MobileActionSpec, send func(app.MobileInput)) {
	bound := mobileCollectSpecValues(actions, "key", func(a v1.MobileActionSpec) string { return a.Key })
	if len(bound) == 0 {
		return
	}
	quickShown := make(map[string]bool, len(mobileQuickKeyDefs))
	var quick []struct{ key, label string }
	for _, def := range mobileQuickKeyDefs {
		if slices.Contains(bound, def.key) {
			quick = append(quick, def)
			quickShown[def.key] = true
		}
	}
	var extra []string
	for _, k := range bound {
		if !quickShown[k] {
			extra = append(extra, k)
		}
	}
	ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center), s.Wrap(true)).Children(func() {
		ui.Text("系统按键").Style(s.FontWeight(s.Semibold))
		for _, def := range quick {
			k := def.key
			ui.Button(def.label).OnClick(func() { send(app.MobileInput{Kind: "key", Key: k}) })
		}
		if len(extra) > 0 {
			picked := ui.NewSignal("")
			ui.Select(picked, extra).Label("其他按键")
			ui.Button("发送按键").Disabled(func() bool { return picked.Get() == "" }).OnClick(func() {
				send(app.MobileInput{Kind: "key", Key: picked.Peek()})
			})
		}
	})
}

func mobileTextInput(channels []string, send func(app.MobileInput)) {
	channel := ui.NewSignal(channels[0])
	text := ui.NewSignal("")
	ui.OnCleanup(func() { text.Set("") })
	ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center), s.Wrap(true)).Children(func() {
		ui.Select(channel, channels).Label("文本通道")
		ui.TextInput(text).Password(true).Placeholder("输入文本（提交后清空，不入日志）").Label("移动端文本").Style(s.Grow(1), s.MinWidth(180))
		ui.Button("发送文本").Disabled(func() bool { return text.Get() == "" || channel.Get() == "" }).OnClick(func() {
			raw := text.Peek()
			text.Set("")
			send(app.MobileInput{Kind: "type", TextChannel: channel.Peek(), Text: raw})
		})
	})
}

func mobileAppActions(w *workflowUI, m app.MobileState, send func(app.MobileInput), canLaunch, canStop, canClear bool) {
	pkg := ui.NewSignal("")
	if len(m.Active.Bound.AllowedPackages) == 1 {
		pkg.Set(m.Active.Bound.AllowedPackages[0])
	}
	ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center), s.Wrap(true)).Children(func() {
		ui.Text("应用包名").Style(s.FontWeight(s.Semibold))
		if len(m.Active.Bound.AllowedPackages) > 0 {
			ui.Select(pkg, m.Active.Bound.AllowedPackages).Label("选择允许的应用包名")
		}
		ui.TextInput(pkg).Placeholder("com.example.app").Label("应用包名").Style(s.Width(220))
		disabled := func() bool { return strings.TrimSpace(pkg.Get()) == "" }
		if canLaunch {
			ui.Button("启动应用").Disabled(disabled).OnClick(func() {
				send(app.MobileInput{Kind: "launch_app", PackageName: strings.TrimSpace(pkg.Peek())})
			})
		}
		if canStop {
			ui.Button("停止应用…").Disabled(disabled).OnClick(func() {
				target := strings.TrimSpace(pkg.Peek())
				w.confirm("强制停止应用", "将执行 stop_app 停止 "+target+"，未保存状态可能丢失。", func() error {
					send(app.MobileInput{Kind: "stop_app", PackageName: target})
					return nil
				})
			})
		}
		if canClear {
			ui.Button("清除数据…").Disabled(disabled).OnClick(func() {
				target := strings.TrimSpace(pkg.Peek())
				w.confirm("清除应用数据", "高风险操作：将执行 pm_clear 永久清除 "+target+" 的全部本地数据。", func() error {
					send(app.MobileInput{Kind: "pm_clear", PackageName: target})
					return nil
				})
			})
		}
	})
}

func mobileSettingsPut(w *workflowUI, namespaces []string, send func(app.MobileInput)) {
	ns := ui.NewSignal(namespaces[0])
	key := ui.NewSignal("")
	val := ui.NewSignal("")
	ui.OnCleanup(func() { val.Set("") })
	ui.Row().Style(s.Width(s.Fill), s.Gap(8), s.Align(s.Center), s.Wrap(true)).Children(func() {
		ui.Text("系统设置").Style(s.FontWeight(s.Semibold))
		ui.Select(ns, namespaces).Label("设置命名空间")
		ui.TextInput(key).Placeholder("setting_key").Label("设置键名").Style(s.Width(160))
		ui.TextInput(val).Password(true).Placeholder("设置值").Label("设置值").Style(s.Width(160))
		ui.Button("写入设置…").Disabled(func() bool { return strings.TrimSpace(key.Get()) == "" || ns.Get() == "" }).OnClick(func() {
			chosenNS := ns.Peek()
			chosenKey := strings.TrimSpace(key.Peek())
			chosenVal := val.Peek()
			val.Set("")
			w.confirm("写入 Android 系统设置", "高风险操作：将修改 "+chosenNS+" / "+chosenKey+"。请确认该键名和值在预期范围内。", func() error {
				send(app.MobileInput{Kind: "settings_put", Namespace: chosenNS, SettingKey: chosenKey, SettingValue: chosenVal})
				return nil
			})
		})
	})
}
