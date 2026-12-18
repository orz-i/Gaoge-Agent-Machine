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

type mobileActions struct {
	terminalTestActions
	commands []app.MobileCommand
	inputs   []app.MobileInput
	signed   bool
	hidden   bool
}

func (a *mobileActions) ManageMobile(cmd app.MobileCommand, authorization string) error {
	a.commands = append(a.commands, cmd)
	a.signed = authorization == "mobile-approval"
	return nil
}

func (a *mobileActions) HideMobile() { a.hidden = true }

func (a *mobileActions) ApplyMobile(cmd app.MobileCommand, input app.MobileInput) error {
	a.commands = append(a.commands, cmd)
	a.inputs = append(a.inputs, input)
	return nil
}

func androidSnapshot(mobile app.MobileState) app.Snapshot {
	model := nativeRegressionSnapshot()
	model.Machines = []app.Machine{{ID: "android-demo", Backend: "android", State: "running", OS: "android", Arch: "arm64"}}
	model.SelectedMachine = "android-demo"
	model.Mobile = mobile
	return model
}

func mobileTester(t *testing.T, mobile app.MobileState) (*ui.Tester, *ui.Signal[app.Snapshot], *mobileActions) {
	t.Helper()
	state := ui.NewSignalFunc(androidSnapshot(mobile), nil)
	a := &mobileActions{}
	tt := ui.NewTester(func() { render(state, a) }, 1180, 960)
	t.Cleanup(tt.Close)
	viewClick(t, tt, "移动端")
	if len(a.commands) != 0 {
		t.Fatal("navigation initiated a mobile request")
	}
	return tt, state, a
}

func TestMobileViewDiscoveryAndAndroidBadge(t *testing.T) {
	state := ui.NewSignalFunc(androidSnapshot(app.MobileState{}), nil)
	a := &mobileActions{}
	tt := ui.NewTester(func() { render(state, a) }, 1180, 960)
	t.Cleanup(tt.Close)
	tt.Frame()
	if !tt.HasText("Android") {
		t.Fatal("expected Android badge in machines list")
	}
	viewClick(t, tt, "移动端")
	viewClick(t, tt, "查询能力和会话")
	if len(a.commands) != 1 || a.commands[0].Kind != "discover" {
		t.Fatal("expected discover command")
	}
	offer := v1.MobileProfile{
		Target:        v1.MobileTargetInteractive,
		InputPolicy:   v1.MobilePolicyReadOnly,
		PrivilegeTier: v1.MobilePrivilegeADBShell,
		Observations:  []string{v1.MobileObservationWindows, v1.MobileObservationTree},
		Actions:       []v1.MobileActionSpec{},
	}
	model := state.Peek()
	model.Mobile = app.MobileState{
		Generation:   3,
		Loaded:       true,
		Device:       &v1.MobileDeviceInfo{Platform: "android", Model: "OnePlus 8T", OSVersion: "14", SDKInt: 34, Transport: "usb", SerialSuffix: "...a6a3"},
		Displays:     []v1.MobileDisplay{{ID: "0", Name: "主屏", Primary: true, Width: 1080, Height: 2400, Rotation: 0}},
		Capabilities: []v1.MobileProfile{offer},
	}
	state.Set(model)
	tt.Frame()
	if !tt.HasText("OnePlus 8T") || !tt.HasText("USB") || !tt.HasText("L1 · ADB Shell") {
		t.Fatal("missing mobile device header metadata")
	}
	if entry, ok := tt.AccessNamed("协商只读…"); !ok || !entry.Disabled {
		t.Fatal("expected interactive offer button disabled before display selection")
	}
	viewClick(t, tt, "选择显示 1")
	viewClick(t, tt, "协商只读…")
	viewClick(t, tt, "确认执行")
	if len(a.commands) != 2 || a.commands[1].Kind != "open" || a.commands[1].DisplayID != "0" {
		t.Fatal("expected open command with display 0")
	}
}

func TestMobileViewPrivilegedBannerAndOverlays(t *testing.T) {
	bound := v1.MobileProfile{
		Target:          v1.MobileTargetManaged,
		InputPolicy:     v1.MobilePolicyShared,
		PrivilegeTier:   v1.MobilePrivilegeRoot,
		AllowedPackages: []string{"com.example.app"},
		Observations:    []string{v1.MobileObservationScreenshot, v1.MobileObservationWindows},
		Actions:         []v1.MobileActionSpec{{Kind: "stop_app"}},
	}
	m := app.MobileState{
		Generation:         7,
		HasLease:           true,
		SecureBlocked:      true,
		OrientationChanged: true,
		Active: app.MobileInfo{
			ID:             "ms-1",
			DisplayID:      "2",
			Owner:          "agent",
			Epoch:          2,
			Width:          720,
			Height:         1280,
			Rotation:       90,
			Bound:          bound,
			SharedChannels: []string{v1.MobileSharedChannelAudio, v1.MobileSharedChannelClipboard},
			Expires:        time.Now().Add(time.Hour),
		},
	}
	tt, _, a := mobileTester(t, m)
	tt.Frame()
	for _, want := range []string{"L3 · Root", "高权限会话", "FLAG_SECURE", "audio、clipboard", "屏幕方向或尺寸已变化", "gam.mobile.control.v1", "client.SignMobileControl"} {
		if !tt.HasText(want) {
			t.Fatalf("missing expected text %q", want)
		}
	}
	viewClick(t, tt, "手动接管…")
	viewFill(t, tt, "换权签名", "mobile-approval")
	if strings.Contains(strings.Join(tt.Texts(), ""), "mobile-approval") {
		t.Fatal("signature leaked to visible text")
	}
	viewClick(t, tt, "提交换权")
	if len(a.commands) != 1 || a.commands[0].Kind != "manual" || !a.signed {
		t.Fatal("expected manual transfer submission with signature")
	}
	viewClick(t, tt, "立即停写并关闭")
	if len(a.commands) != 2 || a.commands[1].Kind != "close" {
		t.Fatal("emergency stop should dispatch close immediately")
	}
	viewClick(t, tt, "连接")
	if !a.hidden {
		t.Fatal("navigating away should call HideMobile")
	}
}

func TestMobilePickerTapAndDragSwipe(t *testing.T) {
	frame := image.NewRGBA(image.Rect(0, 0, 200, 400))
	draw.Draw(frame, frame.Bounds(), image.NewUniform(color.RGBA{R: 30, G: 60, B: 120, A: 255}), image.Point{}, draw.Src)
	bound := v1.MobileProfile{
		Target:          v1.MobileTargetInteractive,
		InputPolicy:     v1.MobilePolicyShared,
		PrivilegeTier:   v1.MobilePrivilegeAppSandbox,
		AllowedPackages: []string{"com.example.app"},
		Observations:    []string{v1.MobileObservationScreenshot, v1.MobileObservationWindows},
		Actions: []v1.MobileActionSpec{
			{Kind: "tap", CoordSpace: "frame"},
			{Kind: "long_press", CoordSpace: "frame"},
			{Kind: "swipe", CoordSpace: "frame"},
			{Kind: "key", Key: "back"},
		},
	}
	m := app.MobileState{
		Generation:   10,
		FrameVersion: 4,
		HasLease:     true,
		ObservedAt:   time.Now(),
		Frame:        frame,
		Active: app.MobileInfo{
			ID:        "ms-2",
			DisplayID: "0",
			Owner:     "manual",
			Epoch:     2,
			Width:     200,
			Height:    400,
			Bound:     bound,
			Expires:   time.Now().Add(time.Hour),
		},
	}
	tt, _, a := mobileTester(t, m)
	tt.Resize(1180, 1280)
	preview, ok := tt.AccessNamed("移动端单帧预览")
	if !ok || preview.Bounds.Empty() {
		t.Fatal("missing mobile preview canvas")
	}
	center := ui.Point{X: preview.Bounds.X + preview.Bounds.W/2, Y: preview.Bounds.Y + preview.Bounds.H/2}
	tt.ClickAt(center)
	if len(a.commands) != 0 {
		t.Fatal("clicking canvas must not auto-send tap")
	}
	viewClick(t, tt, "发送点按")
	if len(a.inputs) != 1 || a.inputs[0].Kind != "tap" || a.inputs[0].Pixel == nil {
		t.Fatalf("expected tap input, got %+v", a.inputs)
	}
	from := ui.Point{X: center.X, Y: center.Y + 60}
	to := ui.Point{X: center.X, Y: center.Y - 60}
	tt.Drag(from, to)
	viewClick(t, tt, "发送滑动 (300ms)")
	if len(a.inputs) != 2 || a.inputs[1].Kind != "swipe" || a.inputs[1].Pixel == nil || a.inputs[1].EndPixel == nil {
		t.Fatalf("expected swipe input, got %+v", a.inputs)
	}
	if a.inputs[1].Pixel.Y <= a.inputs[1].EndPixel.Y {
		t.Fatalf("expected upward swipe, got %v -> %v", a.inputs[1].Pixel, a.inputs[1].EndPixel)
	}
	viewClick(t, tt, "返回")
	if len(a.inputs) != 3 || a.inputs[2].Kind != "key" || a.inputs[2].Key != "back" {
		t.Fatalf("expected back key input, got %+v", a.inputs)
	}
}

func TestMobileTargetedTreeRedactionAndInvoke(t *testing.T) {
	bound := v1.MobileProfile{
		Target:          v1.MobileTargetInteractive,
		InputPolicy:     v1.MobilePolicyTargeted,
		PrivilegeTier:   v1.MobilePrivilegeAppSandbox,
		AllowedPackages: []string{"com.example.app"},
		Observations:    []string{v1.MobileObservationWindows, v1.MobileObservationTree},
		Actions:         []v1.MobileActionSpec{{Kind: "invoke", Mode: "accessibility"}},
	}
	m := app.MobileState{
		Generation: 2,
		HasLease:   true,
		ObservedAt: time.Now(),
		TreeWindow: "w-1",
		Elements: []app.MobileElement{
			{Ref: "e-pw", Role: "textfield", Name: "secret-123", Password: true, WindowID: "w-1"},
			{Ref: "e-ok", Role: "button", Name: "继续", Clickable: true, WindowID: "w-1"},
		},
		Active: app.MobileInfo{
			ID: "ms-3", DisplayID: "0", Owner: "manual", Epoch: 2, Bound: bound, Expires: time.Now().Add(time.Hour),
		},
	}
	tt, _, a := mobileTester(t, m)
	tt.Frame()
	if strings.Contains(strings.Join(tt.Texts(), ""), "secret-123") {
		t.Fatal("password element name leaked")
	}
	if !tt.HasText("[密码内容已隐藏]") {
		t.Fatal("missing password redaction label")
	}
	viewClick(t, tt, "点击控件")
	if len(a.inputs) != 1 || a.inputs[0].Kind != "invoke" || a.inputs[0].Ref != "e-ok" || a.inputs[0].WindowID != "w-1" {
		t.Fatalf("expected invoke e-ok, got %+v", a.inputs)
	}
}
