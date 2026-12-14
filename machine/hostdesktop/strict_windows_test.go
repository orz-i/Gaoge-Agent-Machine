//go:build windows

package hostdesktop

import (
	"errors"
	"syscall"
	"testing"
	"unicode/utf16"
	"unsafe"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func TestStrictWindowsGeometry(t *testing.T) {
	if unsafe.Sizeof(windowsGUIThread{}) != 72 || unsafe.Sizeof(windowsDisplayDevice{}) != 840 {
		t.Fatal("wrong 64-bit GUITHREADINFO or DISPLAY_DEVICEW layout")
	}
	device := windowsDisplayDevice{flags: 1}
	copy(device.device[:], utf16.Encode([]rune("monitor-1")))
	id, ok := device.source("DISPLAY2")
	if !ok || id == "" {
		t.Fatal("no identity for attached monitor")
	}
	d := v1.DesktopDisplay{ID: id, X: -2560, Y: -120, Width: 2560, Height: 1440, ScaleFactor: 1.5, DPI: 144}
	_, _, x, y, err := mapDesktopPointToVirtualDesktop(2559, 1439, "frame", d.Width, d.Height, d, -2560, -120, 4480, 1440)
	if err != nil || x != -1 || y != 1319 {
		t.Fatalf("incorrect DPI conversion: %d,%d, %v", x, y, err)
	}
	copy(device.device[:], utf16.Encode([]rune("monitor-2")))
	if next, ok := device.source("DISPLAY2"); !ok || next == id {
		t.Fatal("replacement inherited old identity")
	}
	device.flags = 0
	if _, ok := device.source("DISPLAY2"); ok {
		t.Fatal("unplugged display remained eligible")
	}
}

func TestStrictWindowsUIARejectsIncompleteEvidence(t *testing.T) {
	var vtable [85]uintptr
	node := uiaObject{vtable: &vtable}
	vtable[uiaCurrentProcessID] = syscall.NewCallback(func(_ uintptr, pid *int32) uintptr {
		*pid = 27
		return 0
	})
	if _, err := uiaOwner(&node, 0, 28, false); !errors.Is(err, v1.ErrElementStale) {
		t.Fatalf("foreign owner: %v", err)
	}
	vtable[uiaCurrentHWND] = syscall.NewCallback(func(_ uintptr, native *uintptr) uintptr {
		*native = 0
		return 0
	})
	vtable[uiaCurrentControlType] = syscall.NewCallback(func(_ uintptr, kind *int32) uintptr {
		*kind = 50032 // UIA_WindowControlTypeId
		return 0
	})
	if _, err := uiaOwner(&node, 1, 27, false); !errors.Is(err, v1.ErrElementStale) {
		t.Fatalf("accepted virtual child window: %v", err)
	}
	vtable[uiaCurrentEnabled] = syscall.NewCallback(func(_ uintptr, enabled *int32) uintptr {
		*enabled = 1
		return 0
	})
	vtable[uiaCurrentPassword] = syscall.NewCallback(func(_ uintptr, _ *int32) uintptr { return 0x80040201 })
	if err := strictUIASend(t.Context(), &node, v1.DesktopAction{Kind: "invoke"}, nil); !errors.Is(err, v1.ErrElementStale) {
		t.Fatalf("unknown password status: %v", err)
	}
}
