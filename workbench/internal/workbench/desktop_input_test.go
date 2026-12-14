package workbench

import (
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/app"
)

func manualDesktopFrame() app.DesktopState {
	p := v1.DesktopProfile{
		Target: "managed", InputPolicy: "isolated", AppID: "org.example.editor", Observations: []string{"screenshot"},
		Actions: []v1.DesktopActionSpec{{Kind: "click", Button: "left", CoordSpace: "frame"}, {Kind: "type"}, {Kind: "key", Key: "enter"}},
	}
	return app.DesktopState{
		Generation: 24, FrameVersion: 11, HasLease: true, ObservedAt: time.Now(), Frame: image.NewRGBA(image.Rect(0, 0, 800, 600)),
		Active: app.DesktopInfo{ID: "sid", DisplayID: "screen", Owner: "manual", Epoch: 2, Bound: p, Width: 800, Height: 600, Expires: time.Now().Add(time.Hour)},
	}
}

func TestDesktopPickerTracksRenderedPixels(t *testing.T) {
	for _, scale := range []float32{1, 1.25, 1.5, 2} {
		t.Run(fmt.Sprint(scale), func(t *testing.T) {
			d := manualDesktopFrame()
			frame := image.NewRGBA(d.Frame.Bounds())
			marker := color.RGBA{R: 255, G: 64, B: 178, A: 255}
			target := image.Rect(169, 103, 189, 123)
			draw.Draw(frame, target, image.NewUniform(marker), image.Point{}, draw.Src)
			d.Frame = frame
			tt, state, a := desktopTester(t, d)
			tt.SetScale(scale)
			for i, width := range []float32{1180, 900} {
				tt.Resize(width, 1350)
				preview, found := tt.AccessNamed("桌面单帧预览")
				if !found || preview.Bounds.Empty() {
					t.Fatal("manual frame is missing")
				}
				// Find the actual marker in the Tester's memory renderer,
				// independently of the workbench's coordinate conversion.
				pixels := tt.Image()
				var region image.Rectangle
				for y := 0; y < pixels.Bounds().Dy(); y++ {
					for x := 0; x < pixels.Bounds().Dx(); x++ {
						if pixels.RGBAAt(x, y) == marker {
							region = region.Union(image.Rect(x, y, x+1, y+1))
						}
					}
				}
				if region.Empty() {
					t.Fatal("rendered frame omitted the marker")
				}
				click := ui.Point{X: float32(region.Min.X+region.Max.X) / (2 * scale), Y: float32(region.Min.Y+region.Max.Y) / (2 * scale)}
				tt.ClickAt(click)
				tt.ClickAt(ui.Point{X: preview.Bounds.X + 1, Y: click.Y})
				if send, ok := tt.AccessNamed("发送左击"); !ok || !send.Disabled {
					t.Fatal("letterbox hit retained a sendable coordinate")
				}
				tt.ClickAt(click)
				if len(a.commands) != i {
					t.Fatal("picking a point sent input without confirmation")
				}
				viewClick(t, tt, "发送左击")
				if len(a.inputs) != i+1 || a.inputs[i].Pixel == nil || !a.inputs[i].Pixel.In(target) {
					t.Fatalf("point outside rendered target at width %g", width)
				}
				if cmd := a.commands[i]; cmd.Generation != d.Generation || cmd.FrameVersion != d.FrameVersion || cmd.Target != state.Peek().Target() {
					t.Fatal("input not tied to displayed frame and target")
				}
			}
		})
	}
}

func TestDesktopManualBoundFormsAndCleanup(t *testing.T) {
	d := manualDesktopFrame()
	tt, state, a := desktopTester(t, d)
	tt.Resize(900, 1350)
	viewFill(t, tt, "帧像素 X", "800")
	viewFill(t, tt, "帧像素 Y", "0")
	if btn, ok := tt.AccessNamed("发送左击"); !ok || !btn.Disabled {
		t.Fatal("out of bounds pixel accepted")
	}
	viewFill(t, tt, "帧像素 X", "0")
	viewClick(t, tt, "发送左击")
	if len(a.inputs) != 1 || a.inputs[0].Pixel == nil || *a.inputs[0].Pixel != (image.Point{}) {
		t.Fatal("explicit zero pixel lost")
	}
	const text = "私有文本-123"
	viewFill(t, tt, "私有桌面文本", text)
	if field, ok := tt.AccessNamed("私有桌面文本"); !ok || field.Value != "" || strings.Contains(strings.Join(tt.Texts(), ""), text) {
		t.Fatal("text exposed by desktop input form")
	}
	viewClick(t, tt, "发送文本")
	if len(a.inputs) != 2 || a.inputs[1].Kind != "type" || a.inputs[1].Text != text {
		t.Fatal("missing text input")
	}
	if btn, ok := tt.AccessNamed("发送文本"); !ok || !btn.Disabled {
		t.Fatal("text editor retained submitted argument")
	}
	viewClick(t, tt, "选择单键")
	viewClick(t, tt, "enter")
	viewClick(t, tt, "发送单键")
	if len(a.inputs) != 3 || a.inputs[2].Kind != "key" || a.inputs[2].Key != "enter" {
		t.Fatal("missing exact bound key")
	}
	viewFill(t, tt, "私有桌面文本", text)
	model := state.Peek()
	model.Desktop.Generation++
	model.Desktop.FrameVersion++
	model.Desktop.Active.Bound.Actions = []v1.DesktopActionSpec{{Kind: "type"}}
	state.Set(model)
	tt.Frame()
	if btn, ok := tt.AccessNamed("发送文本"); !ok || !btn.Disabled || tt.HasText("发送左击") || tt.HasText("发送单键") {
		t.Fatal("new frame inherited form data or unbound actions")
	}
	model.Desktop.Generation++
	model.Desktop.Active.Owner = "agent"
	state.Set(model)
	tt.Frame()
	if tt.HasText("发送文本") || tt.HasText("开始连续预览") {
		t.Fatal("agent frame offered manual or automatic input")
	}
}

func TestDesktopLivePreviewWaitsForEachFrameAndStops(t *testing.T) {
	d := manualDesktopFrame()
	d.Previewing = true
	tt, state, a := desktopTester(t, d)
	if tt.HasText("发送文本") || tt.HasText("发送左击") || tt.HasText("发送单键") {
		t.Fatal("live frames accepted actions")
	}
	tt.Advance(5 * time.Second)
	if len(a.commands) != 1 || a.commands[0].Kind != "preview" || a.commands[0].FrameVersion != d.FrameVersion {
		t.Fatal("expected one live observation at displayed version")
	}
	model := state.Peek()
	model.Desktop.Generation++
	model.Desktop.Action.Busy = true
	state.Set(model)
	tt.Advance(5 * time.Second)
	if len(a.commands) != 1 {
		t.Fatal("queued concurrent observation during slow read")
	}
	model.Desktop.FrameVersion++
	model.Desktop.Action.Busy = false
	state.Set(model)
	tt.Frame()
	viewClick(t, tt, "停止并清除预览")
	if !a.hidden {
		t.Fatal("stop did not clear the preview")
	}
	model.Desktop.Previewing = false
	model.Desktop.Frame, model.Desktop.FrameVersion, model.Desktop.ObservedAt = nil, 0, time.Time{}
	state.Set(model)
	tt.Frame()
	tt.Advance(5 * time.Second)
	if len(a.commands) != 1 {
		t.Fatal("timer survived stop")
	}
}
