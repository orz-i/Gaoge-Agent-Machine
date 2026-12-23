//go:build windows

package hostdesktop

import (
	"bytes"
	"context"
	"image"
	"runtime"
	"testing"
	"time"
	"unsafe"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func TestHostDesktopWindowsSmoke(t *testing.T) {
	if !HostDesktopAvailable() {
		t.Skip("no interactive Windows input desktop")
	}
	displays, err := EnumDisplays()
	if err != nil || len(displays) == 0 {
		t.Fatalf("displays: %+v %v", displays, err)
	}
	for _, display := range displays {
		if display.Width <= 0 || display.Height <= 0 || display.ScaleFactor <= 0 {
			t.Fatalf("invalid display: %+v", display)
		}
	}
	before := hostGDIHandleCount()
	goroutines := runtime.NumGoroutine()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	d, err := StartHostDesktop(ctx, HostDesktopOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	})
	// Keep the single end-to-end deadline. Emit only timings (not display
	// contents or window titles) so a slow frame can be distinguished from
	// a slow final snapshot on a coverage-instrumented native runner.
	var pngTimes, jpegTimes []time.Duration
	var snapshotTime time.Duration
	defer func() {
		t.Logf("primary capture %dx%d; PNG=%v JPEG=%v snapshot=%v",
			displays[0].Width, displays[0].Height, pngTimes, jpegTimes, snapshotTime)
	}()
	for range 3 {
		start := time.Now()
		png, err := d.Screenshot(ctx)
		pngTimes = append(pngTimes, time.Since(start))
		if err != nil {
			t.Fatal(err)
		}
		config, format, err := image.DecodeConfig(bytes.NewReader(png))
		if err != nil || format != "png" || config.Width < 1 {
			t.Fatalf("PNG: %+v %s %v", config, format, err)
		}
		start = time.Now()
		jpeg, width, height, _, err := captureDisplay(displays[0], 1280, 800, "jpeg", 60)
		jpegTimes = append(jpegTimes, time.Since(start))
		if err != nil {
			t.Fatal(err)
		}
		config, format, err = image.DecodeConfig(bytes.NewReader(jpeg))
		if err != nil || format != "jpeg" || config.Width != width || config.Height != height {
			t.Fatalf("JPEG: %+v %s %v", config, format, err)
		}
	}
	start := time.Now()
	state, err := d.Snapshot(ctx)
	snapshotTime = time.Since(start)
	if err != nil || state.Windows == nil {
		t.Fatalf("snapshot: nil windows=%t err=%v", state.Windows == nil, err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if after := hostGDIHandleCount(); after > before+2 {
		t.Fatalf("GDI handles leaked: %d -> %d", before, after)
	}
	if after := runtime.NumGoroutine(); after > goroutines+2 {
		t.Fatalf("goroutines leaked: %d -> %d", goroutines, after)
	}
}

func hostGDIHandleCount() uintptr {
	return hostCall(hostUser32, "GetGuiResources", ^uintptr(0), 0)
}

func TestHostDesktopWindowsInputLayoutAndLedger(t *testing.T) {
	if unsafe.Sizeof(hostWinInput{}) != 40 || unsafe.Sizeof(hostMouseInput{}) != 32 || unsafe.Sizeof(hostKeyInput{}) != 24 {
		t.Fatal("invalid Windows INPUT ABI")
	}
	w := &hostWindowsDriver{held: make(map[hostHeldInput]struct{})}
	events := hostUnicodeEvents("浣犲ソ馃榾")
	if len(events) != 8 {
		t.Fatalf("UTF-16 input events: %d", len(events))
	}
	for _, event := range events {
		w.recordHostInput(event)
	}
	if len(w.held) != 0 {
		t.Fatal("Unicode pairs left held inputs")
	}
	down := hostMappedKeyEvent(0x11, false)
	w.recordHostInput(down)
	chord := w.hostChordEvents([]uint16{0x11, 'C'}, "press")
	if len(chord) != 2 {
		t.Fatal("chord must not release previously held Ctrl")
	}
	for _, event := range chord {
		w.recordHostInput(event)
	}
	if len(w.held) != 1 {
		t.Fatal("held Ctrl ledger changed")
	}
}

func TestHostDesktopScaleHostPixelsBoxAndCopy(t *testing.T) {
	// 1. 1:1 direct BGRA -> RGBA lossless copy.
	bgra1x1 := []byte{10, 20, 30, 0, 40, 50, 60, 0} // two pixels: (R=30,G=20,B=10), (R=60,G=50,B=40)
	exact := scaleHostPixels(bgra1x1, 2, 1, 2, 1)
	if exact.RGBAAt(0, 0).R != 30 || exact.RGBAAt(0, 0).G != 20 || exact.RGBAAt(0, 0).B != 10 || exact.RGBAAt(0, 0).A != 255 ||
		exact.RGBAAt(1, 0).R != 60 || exact.RGBAAt(1, 0).G != 50 || exact.RGBAAt(1, 0).B != 40 || exact.RGBAAt(1, 0).A != 255 {
		t.Fatalf("1:1 copy mismatch: %+v %+v", exact.RGBAAt(0, 0), exact.RGBAAt(1, 0))
	}

	// 2. 2x2 black/white checkerboard downscaled to 1x1 must anti-alias to mid-gray (128), not pure black/white.
	checker := []byte{
		0, 0, 0, 255, 255, 255, 255, 255,
		255, 255, 255, 255, 0, 0, 0, 255,
	}
	avg := scaleHostPixels(checker, 2, 2, 1, 1)
	px := avg.RGBAAt(0, 0)
	if px.R != 128 || px.G != 128 || px.B != 128 || px.A != 255 {
		t.Fatalf("checkerboard box downscale = %+v, want (128,128,128,255)", px)
	}

	// 3. 4x4 colored quadrants downscaled to 2x2 averages each quadrant cleanly.
	quad := make([]byte, 4*4*4)
	setBGRA := func(x, y int, r, g, b byte) {
		off := (y*4 + x) * 4
		quad[off], quad[off+1], quad[off+2], quad[off+3] = b, g, r, 255
	}
	for y := range 4 {
		for x := range 4 {
			switch {
			case x < 2 && y < 2:
				setBGRA(x, y, 200, 0, 0)
			case x >= 2 && y < 2:
				setBGRA(x, y, 0, 100, 0)
			case x < 2 && y >= 2:
				setBGRA(x, y, 0, 0, 240)
			default:
				if (x+y)%2 == 0 {
					setBGRA(x, y, 100, 200, 50)
				} else {
					setBGRA(x, y, 200, 100, 150)
				}
			}
		}
	}
	down := scaleHostPixels(quad, 4, 4, 2, 2)
	if c := down.RGBAAt(0, 0); c.R != 200 || c.G != 0 || c.B != 0 {
		t.Fatalf("TL quadrant: %+v", c)
	}
	if c := down.RGBAAt(1, 0); c.R != 0 || c.G != 100 || c.B != 0 {
		t.Fatalf("TR quadrant: %+v", c)
	}
	if c := down.RGBAAt(0, 1); c.R != 0 || c.G != 0 || c.B != 240 {
		t.Fatalf("BL quadrant: %+v", c)
	}
	if c := down.RGBAAt(1, 1); c.R != 150 || c.G != 150 || c.B != 100 {
		t.Fatalf("BR quadrant: %+v", c)
	}

	// 4. Upscaling fallback (bilinear) produces smooth gradient without panicking.
	up := scaleHostPixels(checker, 2, 2, 4, 4)
	if up.Bounds().Dx() != 4 || up.Bounds().Dy() != 4 {
		t.Fatalf("upscaled bounds: %+v", up.Bounds())
	}
	mid := up.RGBAAt(1, 1)
	if mid.R == 0 || mid.R == 255 || mid.A != 255 {
		t.Fatalf("expected bilinear interior blend, got %+v", mid)
	}
}

func TestHostDesktopBackgroundScreenPointCoordSpaces(t *testing.T) {
	secondary := v1.DesktopDisplay{ID: "display-2", X: -3840, Y: 0, Width: 3840, Height: 2160}
	for _, tc := range []struct {
		action v1.DesktopAction
		want   hostWinPoint
	}{
		{v1.DesktopAction{CoordSpace: "frame", X: 640, Y: 360}, hostWinPoint{x: -1920, y: 1080}},
		{v1.DesktopAction{CoordSpace: "normalized_1000", X: 500, Y: 500}, hostWinPoint{x: -1920, y: 1080}},
		{v1.DesktopAction{CoordSpace: "normalized", X: 1.0, Y: 1.0}, hostWinPoint{x: -1, y: 2159}},
		{v1.DesktopAction{CoordSpace: "screen", X: -100, Y: 200}, hostWinPoint{x: -100, y: 200}},
	} {
		got, err := hostBackgroundScreenPoint(tc.action, secondary, 1280, 720)
		if err != nil || got != tc.want {
			t.Fatalf("%+v: got %+v err %v, want %+v", tc.action, got, err, tc.want)
		}
	}
}
