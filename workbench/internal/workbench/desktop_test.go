package workbench

import (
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

type desktopActions struct {
	terminalTestActions
	commands []app.DesktopCommand
	inputs   []app.DesktopInput
	signed   bool
	hidden   bool
}

func (a *desktopActions) ManageDesktop(cmd app.DesktopCommand, authorization string) error {
	a.commands = append(a.commands, cmd)
	a.signed = authorization == "test-approval"
	return nil
}

func (a *desktopActions) HideDesktop() { a.hidden = true }

func (a *desktopActions) ApplyDesktop(cmd app.DesktopCommand, input app.DesktopInput) error {
	a.commands = append(a.commands, cmd)
	a.inputs = append(a.inputs, input)
	return nil
}

func desktopTester(t *testing.T, desktop app.DesktopState) (*ui.Tester, *ui.Signal[app.Snapshot], *desktopActions) {
	t.Helper()
	model := nativeRegressionSnapshot()
	model.Desktop = desktop
	state := ui.NewSignalFunc(model, nil)
	a := &desktopActions{}
	tt := ui.NewTester(func() { render(state, a) }, 1180, 780)
	t.Cleanup(tt.Close)
	viewClick(t, tt, "桌面")
	if len(a.commands) != 0 {
		t.Fatal("navigation initiated a desktop request")
	}
	return tt, state, a
}

func TestDesktopViewExplicitChoiceAndConfirmation(t *testing.T) {
	tt, state, a := desktopTester(t, app.DesktopState{})
	viewClick(t, tt, "查询能力和会话")
	if len(a.commands) != 1 || a.commands[0].Kind != "discover" || a.commands[0].Target != state.Peek().Target() {
		t.Fatal("wrong discovery target")
	}
	model := state.Peek()
	p := v1.DesktopProfile{Target: "interactive", InputPolicy: "read_only", Observations: []string{"windows", "tree"}, Actions: []v1.DesktopActionSpec{}}
	model.Desktop = app.DesktopState{
		Generation: 4, Loaded: true, Capabilities: []v1.DesktopProfile{p},
		Displays: []v1.DesktopDisplay{{ID: "d1", Name: "左屏", Width: 800, Height: 600}, {ID: "d2", Name: "右屏", Width: 1600, Height: 900}},
	}
	state.Set(model)
	tt.Frame()
	if !tt.HasText("interactive / read_only") || !tt.HasText("左屏") || !tt.HasText("右屏") || !tt.HasText("windows、tree") {
		t.Fatal("missing real desktop offer details")
	}
	if entry, ok := tt.AccessNamed("协商只读…"); !ok || !entry.Disabled {
		t.Fatal("implicit display choice")
	}
	viewClick(t, tt, "选择显示 2")
	viewClick(t, tt, "协商只读…")
	if len(a.commands) != 1 || !tt.HasText("显示 ID：d2") {
		t.Fatal("missing exact target confirmation")
	}
	viewClick(t, tt, "确认执行")
	if len(a.commands) != 2 || a.commands[1].Kind != "open" || a.commands[1].DisplayID != "d2" || a.commands[1].Generation != 4 {
		t.Fatal("wrong negotiation command")
	}
	model.Desktop = app.DesktopState{Generation: 5, Active: app.DesktopInfo{ID: "s", Bound: p, DisplayID: "d2"}, ObservedAt: time.Now(), Windows: []app.DesktopWindow{{ID: "w", Title: "Editor"}}}
	state.Set(model)
	tt.Frame()
	if tt.HasText("手动接管") || tt.HasText("预览整屏") || !tt.HasText("只读 · 无控制权") {
		t.Fatal("offered actions outside the binding")
	}
	viewClick(t, tt, "读取控件树")
	if got := a.commands[2]; got.Kind != "tree" || got.WindowID != "w" {
		t.Fatal("wrong target window")
	}
	viewClick(t, tt, "关闭会话…")
	model.SelectionGeneration++
	model.Desktop = app.DesktopState{}
	state.Set(model)
	tt.Frame()
	if tt.HasText("确认执行") || len(a.commands) != 3 {
		t.Fatal("stale close confirmation")
	}
}

func TestDesktopViewExternalApprovalAndPreview(t *testing.T) {
	p := v1.DesktopProfile{Target: "managed", InputPolicy: "isolated", AppID: "org.example.editor", Observations: []string{"screenshot"}, Actions: []v1.DesktopActionSpec{
		{Kind: "click", CoordSpace: "frame", Button: "left"}, {Kind: "key", Key: "enter"},
	}}
	d := app.DesktopState{
		Generation: 12, HasLease: true, Active: app.DesktopInfo{ID: "sid", Owner: "agent", Epoch: 3, Bound: p, DisplayID: "d", Width: 800, Height: 600},
	}
	tt, state, a := desktopTester(t, d)
	tt.Resize(900, 640)
	if !tt.HasText("org.example.editor") || !tt.HasText("click frame left、key enter") || tt.HasText("交还 Agent") {
		t.Fatal("incorrect actions or control state")
	}
	viewClick(t, tt, "手动接管…")
	if !tt.HasText("owner=manual · 当前代次 3") {
		t.Fatal("missing signing context")
	}
	viewFill(t, tt, "换权签名", "test-approval")
	if field, ok := tt.AccessNamed("换权签名"); !ok || field.Value != "" || strings.Contains(strings.Join(tt.Texts(), ""), "test-approval") {
		t.Fatal("signature exposed by native form")
	}
	viewClick(t, tt, "提交换权")
	if len(a.commands) != 1 || a.commands[0].Kind != "manual" || !a.signed {
		t.Fatal("missing manual command or approval")
	}
	if _, ok := tt.AccessNamed("换权签名"); ok {
		t.Fatal("password editor survived submission")
	}
	model := state.Peek()
	model.Desktop.Generation++
	model.Desktop.Active.Owner = "manual"
	model.Desktop.Active.Epoch++
	frame := image.NewRGBA(image.Rect(0, 0, 8, 6))
	marker := color.RGBA{R: 23, G: 192, B: 61, A: 255}
	draw.Draw(frame, frame.Bounds(), image.NewUniform(marker), image.Point{}, draw.Src)
	model.Desktop.Frame, model.Desktop.ObservedAt = frame, time.Now()
	state.Set(model)
	tt.Resize(1180, 1000)
	preview, found := tt.AccessNamed("桌面单帧预览")
	if !found || preview.Bounds.Empty() || !tt.HasText("交还 Agent") {
		t.Fatal("manual preview unavailable")
	}
	b := preview.Bounds
	deadline := time.Now().Add(3 * time.Second)
	for {
		tt.Frame() // Deliver the asynchronous bitmap to the in-memory renderer.
		pixel := tt.Image().RGBAAt(int(b.X+b.W/2), int(b.Y+b.H/2))
		if pixel == marker {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("preview center = %v, want %v", pixel, marker)
		}
	}
	viewClick(t, tt, "交还 Agent…")
	if field, ok := tt.AccessNamed("提交换权"); !ok || !field.Disabled {
		t.Fatal("prior approval reusable after new epoch")
	}
	viewClick(t, tt, "连接")
	if !a.hidden || len(a.commands) != 1 {
		t.Fatal("navigation retained observation or dispatched control")
	}
}

func TestDesktopConfirmationExpiresWithView(t *testing.T) {
	for _, reason := range []string{"expired", "hidden"} {
		t.Run(reason, func(t *testing.T) {
			tt, state, a := desktopTester(t, manualDesktopFrame())
			viewClick(t, tt, "关闭会话…")
			if !tt.HasText("确认执行") {
				t.Fatal("close confirmation missing")
			}
			if reason == "hidden" {
				tt.SetWindowHidden(true)
				tt.SetWindowHidden(false)
				if !a.hidden {
					t.Fatal("hidden window retained its observation")
				}
			} else {
				model := state.Peek()
				model.Desktop = app.DesktopState{}
				state.Set(model)
			}
			tt.Frame()
			if tt.HasText("确认执行") || len(a.commands) != 0 {
				t.Fatal("desktop confirmation survived its view or dispatched on cleanup")
			}
		})
	}
}
