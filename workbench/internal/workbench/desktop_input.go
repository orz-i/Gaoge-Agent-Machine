package workbench

import (
	"fmt"
	"image"
	"math"
	"slices"
	"strconv"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

// Fit once for painting and picking. MyGo takes logical coordinates and
// snaps each edge to a whole device pixel, including at fractional DPI.
func desktopFit(box ui.Rect, scale float32, size image.Point) ui.Rect {
	if !(box.W > 0 && box.H > 0 && scale > 0) || size.X <= 0 || size.Y <= 0 {
		return ui.Rect{}
	}
	snap := func(v float32) float32 { return float32(math.Floor(float64(v*scale)+0.5)) / scale }
	w, h := float32(size.X), float32(size.Y)
	k := min(box.W/w, box.H/h)
	x, y := box.X+(box.W-w*k)/2, box.Y+(box.H-h*k)/2
	return ui.Rect{X: snap(x), Y: snap(y), W: snap(x+w*k) - snap(x), H: snap(y+h*k) - snap(y)}
}

func desktopPixel(r ui.Rect, x, y float32, size image.Point) (image.Point, bool) {
	if !(x >= r.X && x < r.X+r.W && y >= r.Y && y < r.Y+r.H) {
		return image.Point{}, false
	}
	point := image.Pt(int((x-r.X)*float32(size.X)/r.W), int((y-r.Y)*float32(size.Y)/r.H))
	return point, point.In(image.Rectangle{Max: size})
}

// Picking only fills in the editable coordinates. Sending even a single
// left click requires a separate button on this very frame.
func desktopPicker(d app.DesktopState, send func(app.DesktopInput)) {
	bitmap := ui.NewBitmap(d.Frame)
	size := d.Frame.Bounds().Size()
	x, y := ui.NewSignal(""), ui.NewSignal("")
	var box, fitted ui.Rect
	preview := ui.Box().Role(ui.RoleImage).Label("桌面单帧预览").Style(s.Width(s.Fill), s.Height(420))
	preview.Draw(func(p *ui.Painter, r ui.Rect) {
		box, fitted = r, desktopFit(r, p.Scale(), size)
		p.Image(bitmap, fitted, ui.FillBox)
	}).OnPointer(func(ev ui.PointerEvent) {
		if ev.Kind != ui.PointerPress || ev.Button != 0 {
			return
		}
		point, ok := desktopPixel(fitted, box.X+ev.X, box.Y+ev.Y, size)
		bounds := preview.Bounds()
		if !ok || bounds.W != box.W || bounds.H != box.H {
			x.Set("")
			y.Set("")
			return
		}
		x.Set(strconv.Itoa(point.X))
		y.Set(strconv.Itoa(point.Y))
	})
	ui.Text(fmt.Sprintf("点选画面或填写帧像素，X 0–%d，Y 0–%d。确认坐标后再发送。", size.X-1, size.Y-1)).Style(muted)
	ui.Row().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		ui.Text("X")
		ui.TextInput(x).Placeholder("X").Label("帧像素 X").Style(s.Width(96))
		ui.Text("Y")
		ui.TextInput(y).Placeholder("Y").Label("帧像素 Y").Style(s.Width(96))
		pixel := func() *image.Point {
			xp, xerr := strconv.Atoi(x.Get())
			yp, yerr := strconv.Atoi(y.Get())
			pt := image.Pt(xp, yp)
			if xerr != nil || yerr != nil || !pt.In(d.Frame.Bounds()) {
				return nil
			}
			return &pt
		}
		ui.Button("发送左击").Disabled(func() bool { return pixel() == nil }).OnClick(func() {
			if point := pixel(); point != nil {
				send(app.DesktopInput{Kind: "click", Pixel: point})
			}
		})
	})
}

func desktopManual(w *workflowUI, d app.DesktopState, cmd app.DesktopCommand) {
	ui.Text(fmt.Sprintf("手动操作 · 第 %d 帧 · 每次发送后请重新取帧", cmd.FrameVersion))
	send := func(input app.DesktopInput) { w.result(w.actions.ApplyDesktop(cmd, input)) }
	actions := d.Active.Bound.Actions
	if slices.Contains(actions, v1.DesktopActionSpec{Kind: "click", CoordSpace: "frame", Button: "left"}) {
		desktopPicker(d, send)
	} else {
		// As with the picker, mount the bounded private bitmap together with
		// its form. The text and key buttons must not precede their image.
		ui.Image(ui.NewBitmap(d.Frame)).Label("桌面单帧预览").Style(s.Width(s.Fill), s.Height(420))
	}
	if slices.Contains(actions, v1.DesktopActionSpec{Kind: "type"}) {
		desktopText(send)
	}
	var keys []string
	for _, spec := range actions {
		if spec.Kind == "key" {
			keys = append(keys, spec.Key)
		}
	}
	if len(keys) != 0 {
		ui.Row().Style(s.Gap(8)).Children(func() {
			key := ui.NewSignal("")
			ui.Text("单键")
			ui.Select(key, keys).Label("选择单键")
			ui.Button("发送单键").Disabled(func() bool { return key.Get() == "" }).OnClick(func() {
				send(app.DesktopInput{Kind: "key", Key: key.Peek()})
			})
		})
	}
}

func desktopText(send func(app.DesktopInput)) {
	text := ui.NewSignal("")
	ui.OnCleanup(func() { text.Set("") })
	ui.Row().Style(s.Width(s.Fill), s.Gap(8)).Children(func() {
		ui.TextInput(text).Password(true).Placeholder("单行文本，最多 4096 个 UTF-8 字节").Label("私有桌面文本").Style(s.Grow(1), s.MinWidth(0))
		ui.Button("发送文本").Disabled(func() bool { return text.Get() == "" || len(text.Get()) > 4096 }).OnClick(func() {
			value := text.Peek()
			text.Set("")
			send(app.DesktopInput{Kind: "type", Text: value})
		})
	})
}
