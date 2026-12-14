//go:build darwin

package hostdesktop

import (
	"bytes"
	"context"
	"errors"
	"image/jpeg"
	"image/png"
	"math"
	"testing"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"github.com/ebitengine/purego/objc"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// Tests only use local values, synthetic Quartz bitmaps and mock functions.
// Copy the table so mocks never replace bindings another goroutine is using.
func testDarwinAPI(t *testing.T) *darwinAPI {
	t.Helper()
	native, err := darwinNative()
	if err != nil {
		t.Fatal(err)
	}
	a := *native
	// A missing fixture must fail locally before reaching a system session.
	a.CGSessionCopyCurrentDictionary = nil
	a.CGPreflightScreenCaptureAccess = nil
	a.CGGetActiveDisplayList = nil
	a.CGWindowListCopyWindowInfo = nil
	a.darwinAX = darwinAX{
		AXValueGetTypeID: native.AXValueGetTypeID, AXValueGetValue: native.AXValueGetValue,
		AXUIElementGetTypeID: native.AXUIElementGetTypeID,
	}
	return &a
}

func TestDarwinConsoleAndPermissions(t *testing.T) {
	a := testDarwinAPI(t)
	const uid = 501
	var granted, trusted bool
	a.CGPreflightScreenCaptureAccess = func() bool { return granted }
	a.AXIsProcessTrusted = func() bool { return trusted }
	var session uintptr
	a.CGSessionCopyCurrentDictionary = func() uintptr { return session }
	var releases int
	a.CFRelease = func(v uintptr) {
		if v != session || v == 0 {
			t.Fatalf("release of invalid session %d", v)
		}
		releases++
	}
	if err := a.permissions(uid, false); !errors.Is(err, ErrDesktopLocked) {
		t.Fatalf("headless session returned %v", err)
	}
	session = 1
	values := map[uintptr]uintptr{
		a.keys["kCGSSessionOnConsoleKey"]: a.booleanTrue,
		a.keys["kCGSessionLoginDoneKey"]:  a.booleanTrue,
		a.keys["kCGSSessionUserIDKey"]:    2,
	}
	a.CFDictionaryGetValue = func(_ uintptr, key uintptr) uintptr { return values[key] }
	original := a.CFGetTypeID
	a.CFGetTypeID = func(v uintptr) uintptr {
		if v == 2 {
			return a.CFNumberGetTypeID()
		}
		return original(v)
	}
	a.CFNumberGetValue = func(_ uintptr, _ int, p unsafe.Pointer) bool { *(*float64)(p) = uid; return true }
	if err := a.permissions(uid, true); !errors.Is(err, ErrDesktopCapturePermissionRequired) {
		t.Fatalf("missing recording permission returned %v", err)
	}
	granted = true
	if err := a.permissions(uid, false); err != nil {
		t.Fatalf("authorized preview requires input: %v", err)
	}
	if err := a.permissions(uid, true); !errors.Is(err, ErrDesktopInputPermissionRequired) {
		t.Fatalf("missing Accessibility permission returned %v", err)
	}
	trusted = true
	if err := a.permissions(uid, true); err != nil {
		t.Fatal(err)
	}
	if err := a.permissions(502, true); !errors.Is(err, ErrDesktopLocked) {
		t.Fatalf("another user's session returned %v", err)
	}
	for _, k := range []string{"CGSSessionScreenIsLocked", "kCGSessionLoginDoneKey", "kCGSSessionOnConsoleKey"} {
		key := a.keys[k]
		old := values[key]
		values[key] = a.booleanFalse
		if k == "CGSSessionScreenIsLocked" {
			values[key] = a.booleanTrue
		}
		if err := a.permissions(uid, true); !errors.Is(err, ErrDesktopLocked) {
			t.Fatalf("%s returned %v", k, err)
		}
		values[key] = old
	}
	if releases != 8 {
		t.Fatalf("released %d session dictionaries", releases)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := StartHostDesktop(ctx, HostDesktopOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled startup: %v", err)
	}
}

func TestDarwinMixedDisplaysAndCapturePlan(t *testing.T) {
	a := testDarwinAPI(t)
	ids := []uint32{9, 5, 7}
	a.CGGetActiveDisplayList = func(_ uint32, p, count *uint32) int32 {
		*count = uint32(len(ids))
		copy(unsafe.Slice(p, len(ids)), ids)
		return 0
	}
	a.CGDisplayBounds = func(id uint32) darwinRect {
		return map[uint32]darwinRect{9: {0, 0, 1440, 900}, 5: {1440, 0, 1920, 1080}, 7: {-1080, -640, 1080, 1920}}[id]
	}
	a.CGDisplayCopyDisplayMode = func(id uint32) uintptr { return uintptr(id) }
	a.CGDisplayModeGetWidth = func(id uintptr) uintptr { return 1920 }
	a.CGDisplayModeGetPixelWidth = func(id uintptr) uintptr {
		if id == 5 {
			return 1920
		}
		return 3840
	}
	var releases int
	a.CFRelease = func(uintptr) { releases++ }
	m, err := a.monitors()
	if err != nil || len(m) != 3 || releases != 3 || !m[0].Primary || m[0].ID != "display-9" || m[1].nativeID != 7 || m[1].ScaleFactor != 2 || m[2].ScaleFactor != 1 {
		t.Fatalf("monitors %+v, releases %d, error %v", m, releases, err)
	}
	d := m[1].DesktopDisplay
	r := desktopPhysicalRegion(v1.DesktopRect{X: 250, Y: 250, Width: 500, Height: 500}, d)
	plan, err := planDarwinCapture(d, &r, 3840, 2160)
	if err != nil || plan.source != (darwinRect{270, 480, 540, 960}) || plan.width != 1080 || plan.height != 1920 {
		t.Fatalf("Retina crop %+v, %v", plan, err)
	}
	partial := v1.DesktopRect{X: -1200, Y: -640, Width: 240, Height: 480}
	plan, err = planDarwinCapture(d, &partial, 100, 240)
	if err != nil || plan.source != (darwinRect{0, 0, 120, 480}) || plan.width != 60 || plan.height != 240 {
		t.Fatalf("clipped and scaled crop %+v, %v", plan, err)
	}
	if _, err := planDarwinCapture(m[2].DesktopDisplay, &r, 1280, 800); err == nil {
		t.Fatal("crop outside selected display succeeded")
	}
	displays := []v1.DesktopDisplay{m[0].DesktopDisplay, d, m[2].DesktopDisplay}
	if id := darwinWindowDisplay(v1.DesktopRect{X: -400, Y: -10, Width: 500, Height: 200}, displays); id != d.ID {
		t.Fatalf("window placed on %s", id)
	}
	if _, ok := (darwinRect{0, math.NaN(), 1, 1}).desktop(); ok {
		t.Fatal("non-finite Quartz bounds accepted")
	}
	if got, err := a.captureDisplay(d); err != nil || got.nativeID != 7 {
		t.Fatalf("rotated display identity: %+v %v", got, err)
	}
	ids = []uint32{9, 5}
	if got, err := a.captureDisplay(m[2].DesktopDisplay); err != nil || got.nativeID != 5 {
		t.Fatalf("unplugging a neighbour changed display identity: %+v %v", got, err)
	}
	if _, err := a.captureDisplay(d); !errors.Is(err, ErrDesktopObservationRequired) {
		t.Fatalf("reused position accepted after hotplug: %v", err)
	}
}

type darwinGeometryFixture struct {
	*hostTestDriver
	hostDesktopCaptureSizer
}

func TestDarwinRetinaSessionGeometry(t *testing.T) {
	f := &hostTestDriver{customDisplays: []v1.DesktopDisplay{
		{ID: "primary", Width: 1440, Height: 900, ScaleFactor: 2},
		{ID: "portrait", Width: 800, Height: 1280, X: -800, ScaleFactor: 2},
	}}
	opts := HostDesktopOptions{Width: 2560, Height: 1920}
	d, err := newHostDesktop(t.Context(), opts, darwinGeometryFixture{f, &hostDarwinDriver{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	})
	check := func(w, h int) {
		t.Helper()
		state := d.CachedState()
		display, err := findHostDisplay(state.Displays, state.DisplayID)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := planDarwinCapture(display, nil, opts.Width, opts.Height)
		if err != nil || state.Width != w || state.Height != h || plan.width != w || plan.height != h || f.captures.Load() != 0 {
			t.Fatalf("want %dx%d before first capture, state %+v, plan %+v, err %v", w, h, state, plan, err)
		}
	}
	check(2560, 1600)
	if _, err := d.ExecuteAction(t.Context(), v1.DesktopAction{Kind: "select_display", DisplayID: "portrait"}); err != nil {
		t.Fatal(err)
	}
	check(1200, 1920)
	f.mu.Lock()
	f.customDisplays[1].ScaleFactor = 1.25
	f.mu.Unlock()
	d.refreshDesktopTopology()
	check(1000, 1600)
	f.mu.Lock()
	f.customDisplays = f.customDisplays[:1]
	f.mu.Unlock()
	d.refreshDesktopTopology()
	check(2560, 1600)
}

func TestDarwinCGRectAndConfigurationABI(t *testing.T) {
	var cg struct {
		CGRectOffset func(darwinRect, float64, float64) darwinRect
	}
	if err := bindDarwinFunctions("CoreGraphics", &cg); err != nil {
		t.Fatal(err)
	}
	if got := cg.CGRectOffset(darwinRect{-101.5, -8.25, 57, 39}, 105.5, 21.25); got != (darwinRect{4, 13, 57, 39}) {
		t.Fatalf("CGRect by-value ABI: %+v", got)
	}
	if err := darwinScreenshotReady(); errors.Is(err, ErrHostDesktopUnsupported) {
		t.Skip(err)
	} else if err != nil {
		t.Fatal(err)
	}
	defer darwinPool()()
	p := darwinCapturePlan{source: darwinRect{4, 13, 57, 39}, width: 114, height: 78}
	config, err := p.configuration()
	if err != nil {
		t.Fatal(err)
	}
	defer config.Send(objc.RegisterName("release"))
	if r := objc.Send[darwinRect](config, objc.RegisterName("sourceRect")); r != p.source || int(config.Send(objc.RegisterName("width"))) != p.width || int(config.Send(objc.RegisterName("height"))) != p.height {
		t.Fatalf("incorrect ScreenCaptureKit configuration %+v", r)
	}
}

func TestDarwinWindowDictionary(t *testing.T) {
	a := testDarwinAPI(t)
	var cg struct{ CGRectCreateDictionaryRepresentation func(darwinRect) uintptr }
	var cf struct {
		CFDictionaryCreateMutable func(uintptr, int, uintptr, uintptr) uintptr
		CFDictionarySetValue      func(uintptr, uintptr, uintptr)
		CFNumberCreate            func(uintptr, int, *int32) uintptr
	}
	if err := bindDarwinFunctions("CoreGraphics", &cg); err != nil {
		t.Fatal(err)
	}
	if err := bindDarwinFunctions("CoreFoundation", &cf); err != nil {
		t.Fatal(err)
	}
	dict := cf.CFDictionaryCreateMutable(0, 0, 0, 0)
	defer a.CFRelease(dict)
	set := func(key string, ref uintptr) {
		cf.CFDictionarySetValue(dict, a.keys[key], ref)
		t.Cleanup(func() { a.CFRelease(ref) })
	}
	setNumber := func(key string, n int32) { set(key, cf.CFNumberCreate(0, 3, &n)) }
	set("kCGWindowBounds", cg.CGRectCreateDictionaryRepresentation(darwinRect{-404, 66, 500, 345}))
	set("kCGWindowName", a.newString("😀用户文档"))
	set("kCGWindowOwnerName", a.newString("Editor"))
	set("kCGWindowIsOnscreen", a.CFRetain(a.booleanTrue))
	setNumber("kCGWindowNumber", -17)
	setNumber("kCGWindowOwnerPID", 42)
	setNumber("kCGWindowLayer", 0)
	setNumber("kCGWindowAlpha", 1)
	w, ok := a.readWindow(dict, hostTestDisplays())
	if !ok || w.ID != "4294967279" || w.PID != 42 || w.Title != "😀用户文档" || w.ProcessName != "Editor" || w.DisplayID != "display-2" || w.Bounds.X != -404 {
		t.Fatalf("decoded window: %+v, visible %v", w, ok)
	}
	setNumber("kCGWindowLayer", 25)
	if _, ok := a.readWindow(dict, nil); ok {
		t.Fatal("menu-bar layer returned as an app window")
	}
	setNumber("kCGWindowLayer", 0)
	setNumber("kCGWindowAlpha", 0)
	if _, ok := a.readWindow(dict, nil); ok {
		t.Fatal("invisible window returned")
	}
}

func TestDarwinSyntheticImageEncoding(t *testing.T) {
	a := testDarwinAPI(t)
	var cg struct{ CGBitmapContextCreateImage func(uintptr) uintptr }
	if err := bindDarwinFunctions("CoreGraphics", &cg); err != nil {
		t.Fatal(err)
	}
	space := a.CGColorSpaceCreateWithName(a.srgb)
	if space == 0 {
		t.Fatal("sRGB unavailable")
	}
	defer a.CFRelease(space)
	// Padded BGRA, red on top and blue below. No display object is used.
	bitmap := a.CGBitmapContextCreate(0, 4, 4, 8, 32, space, 2|2<<12)
	if bitmap == 0 {
		t.Fatal("synthetic bitmap allocation failed")
	}
	defer a.CFRelease(bitmap)
	data := unsafe.Slice(a.CGBitmapContextGetData(bitmap), 32*4)
	for y := range 4 {
		for x := range 4 {
			p := data[y*32+x*4:]
			p[3] = 255
			if y < 2 {
				p[2] = 255
			} else {
				p[0] = 255
			}
		}
	}
	ref := cg.CGBitmapContextCreateImage(bitmap)
	if ref == 0 {
		t.Fatal("synthetic image creation failed")
	}
	defer a.CFRelease(ref)
	plan := darwinCapturePlan{width: 2, height: 2}
	frame, err := a.encodeScreenshot(ref, plan, "png", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(frame.data))
	if err != nil || img.Bounds().Dx() != 2 || img.Bounds().Dy() != 2 {
		t.Fatalf("scaled PNG: %v", err)
	}
	topR, _, topB, topA := img.At(0, 0).RGBA()
	bottomR, _, bottomB, bottomA := img.At(0, 1).RGBA()
	if topR <= topB || bottomB <= bottomR || bottomA != 65535 || topA != 65535 {
		t.Fatalf("incorrect image orientation or channels: top %v bottom %v", img.At(0, 0), img.At(0, 1))
	}
	frame, err = a.encodeScreenshot(ref, plan, "jpeg", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := jpeg.Decode(bytes.NewReader(frame.data)); err != nil {
		t.Fatal(err)
	}
	duplicate, err := a.encodeScreenshot(ref, plan, "jpeg", 0, &frame.hash)
	if err != nil || duplicate.hash != frame.hash || len(duplicate.data) != 0 {
		t.Fatalf("duplicate produced %d bytes, %v", len(duplicate.data), err)
	}
}

func TestDarwinLateScreenshotResult(t *testing.T) {
	var late objc.Block
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	retained := 0
	retain := func(v uintptr) uintptr { retained++; return v }
	_, err := darwinScreenshotResult(ctx, retain, func(b objc.Block) {
		late = b.Copy()
		cancel()
	})
	defer late.Release()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("capture returned %v", err)
	}
	late.Invoke(objc.ID(1), objc.ID(0))
	if retained != 0 {
		t.Fatal("late callback leaked a result")
	}
	ctx, cancel = context.WithCancel(t.Context())
	defer cancel()
	_, err = darwinScreenshotResult(ctx, retain, func(b objc.Block) {
		cancel()
		b.Invoke(objc.ID(1), objc.ID(0))
	})
	if !errors.Is(err, context.Canceled) || retained != 0 {
		t.Fatalf("callback retained a result after cancellation: %v, retains %d", err, retained)
	}
	v, err := darwinScreenshotResult(context.Background(), retain, func(b objc.Block) { b.Invoke(objc.ID(2), objc.ID(0)) })
	if v != 2 || err != nil || retained != 1 {
		t.Fatalf("callback result %v, error %v, retains %d", v, err, retained)
	}
	if v, err := darwinScreenshotResult(t.Context(), func(uintptr) uintptr { return 0 }, func(b objc.Block) {
		b.Invoke(objc.ID(2), objc.ID(0))
	}); err == nil || v != 0 {
		t.Fatalf("unretained result %v, error %v", v, err)
	}
}

func TestDarwinScreenshotDeclined(t *testing.T) {
	a := testDarwinAPI(t)
	defer darwinPool()()
	domain := a.newString("com.apple.ScreenCaptureKit.SCStreamErrorDomain")
	defer a.CFRelease(domain)
	failure := objc.ID(objc.GetClass("NSError")).Send(objc.RegisterName("errorWithDomain:code:userInfo:"), objc.ID(domain), -3801, objc.ID(0))
	value, err := darwinScreenshotResult(t.Context(), func(uintptr) uintptr {
		t.Error("retained a rejected result")
		return 0
	}, func(b objc.Block) { b.Invoke(objc.ID(0), failure) })
	if value != 0 || !errors.Is(err, ErrDesktopCapturePermissionRequired) {
		t.Fatalf("declined screenshot returned %v, %v", value, err)
	}
}

// Exercise the Objective-C block's native-to-Go transition on a system queue.
// No ScreenCaptureKit request is made and the payload is a synthetic CFString.
func TestDarwinAsyncCompletion(t *testing.T) {
	a := testDarwinAPI(t)
	var getQueue func(int, uintptr) uintptr
	var async func(uintptr, objc.Block)
	purego.RegisterLibFunc(&getQueue, purego.RTLD_DEFAULT, "dispatch_get_global_queue")
	purego.RegisterLibFunc(&async, purego.RTLD_DEFAULT, "dispatch_async")
	queue := getQueue(0, 0)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	result, err := darwinScreenshotResult(ctx, a.CFRetain, func(callback objc.Block) {
		completion := callback.Copy()
		work := objc.NewBlock(func(objc.Block) {
			defer completion.Release()
			value := a.newString("async completion")
			defer a.CFRelease(value)
			completion.Invoke(objc.ID(value), objc.ID(0))
		})
		defer work.Release()
		async(queue, work)
	})
	if err != nil || result == 0 {
		t.Fatalf("async callback failed: %v", err)
	}
	defer a.CFRelease(result)
	if s := a.text(result, 30); s != "async completion" {
		t.Fatalf("async result %q", s)
	}
}
