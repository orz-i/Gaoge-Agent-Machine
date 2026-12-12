//go:build windows

package machine

import (
	"bytes"
	"context"
	"image"
	"runtime"
	"testing"
	"time"
	"unsafe"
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
		if display.Width <= 0 || display.Height <= 0 {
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
	for range 3 {
		png, err := d.Screenshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		config, format, err := image.DecodeConfig(bytes.NewReader(png))
		if err != nil || format != "png" || config.Width < 1 {
			t.Fatalf("PNG: %+v %s %v", config, format, err)
		}
		jpeg, width, height, _, err := captureDisplay(displays[0], 1280, 800, "jpeg", 60)
		if err != nil {
			t.Fatal(err)
		}
		config, format, err = image.DecodeConfig(bytes.NewReader(jpeg))
		if err != nil || format != "jpeg" || config.Width != width || config.Height != height {
			t.Fatalf("JPEG: %+v %s %v", config, format, err)
		}
	}
	state, err := d.Snapshot(ctx)
	if err != nil || state.Windows == nil {
		t.Fatalf("windows: %+v %v", state, err)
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
	events := hostUnicodeEvents("你好😀")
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
