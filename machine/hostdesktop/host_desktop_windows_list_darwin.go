//go:build darwin

package hostdesktop

import (
	"math"
	"strconv"
	"strings"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func darwinWindowDisplay(bounds v1.DesktopRect, displays []v1.DesktopDisplay) string {
	var id string
	var area int
	for _, d := range displays {
		if clip, ok := clipDesktopRectToDisplay(bounds, d); ok && clip.Width*clip.Height > area {
			area, id = clip.Width*clip.Height, d.ID
		}
	}
	return id
}

func (a *darwinAPI) readWindow(dict uintptr, displays []v1.DesktopDisplay) (v1.DesktopWindow, bool) {
	if !a.is(dict, a.CFDictionaryGetTypeID()) {
		return v1.DesktopWindow{}, false
	}
	get := func(key string) uintptr { return a.CFDictionaryGetValue(dict, a.keys[key]) }
	if layer, ok := a.number(get("kCGWindowLayer")); !ok || layer != 0 {
		return v1.DesktopWindow{}, false
	}
	if alpha, ok := a.number(get("kCGWindowAlpha")); !ok || alpha <= 0 {
		return v1.DesktopWindow{}, false
	}
	if visible, _ := a.boolean(get("kCGWindowIsOnscreen")); !visible {
		return v1.DesktopWindow{}, false
	}
	var rect darwinRect
	b := get("kCGWindowBounds")
	if !a.is(b, a.CFDictionaryGetTypeID()) || !a.CGRectMakeWithDictionaryRepresentation(b, &rect) {
		return v1.DesktopWindow{}, false
	}
	bounds, ok := rect.desktop()
	if !ok || bounds.Width <= 1 || bounds.Height <= 1 {
		return v1.DesktopWindow{}, false
	}
	id, pid, ok := a.windowIdentity(get("kCGWindowNumber"), get("kCGWindowOwnerPID"))
	if !ok {
		return v1.DesktopWindow{}, false
	}
	w := v1.DesktopWindow{
		ID: id, PID: pid, Bounds: bounds,
		ProcessName: a.text(get("kCGWindowOwnerName"), 128), Title: a.text(get("kCGWindowName"), 200),
		DisplayID: darwinWindowDisplay(bounds, displays),
	}
	return w, len(displays) == 0 || w.DisplayID != ""
}

func (a *darwinAPI) windowIdentity(numberRef, pidRef uintptr) (string, int, bool) {
	number, ok := a.number(numberRef)
	pid, pidOK := a.number(pidRef)
	if !ok || !pidOK || pid <= 0 || pid > math.MaxInt32 || number < math.MinInt32 || number > math.MaxUint32 || number == 0 {
		return "", 0, false
	}
	// The dictionary stores a signed SInt32. The public CGWindowID is uint32.
	return strconv.FormatUint(uint64(uint32(int64(number))), 10), int(pid), true
}

// The action paths already know their target and don't need a separate AX
// round-trip for the currently focused application.
func (a *darwinAPI) visibleWindows(displays []v1.DesktopDisplay) ([]v1.DesktopWindow, error) {
	if err := a.captureReady(); err != nil {
		return nil, err
	}
	const onScreenWithoutDesktop = 1 | 1<<4
	list := a.CGWindowListCopyWindowInfo(onScreenWithoutDesktop, 0)
	if list == 0 {
		return nil, ErrDesktopLocked
	}
	defer a.CFRelease(list)
	windows := make([]v1.DesktopWindow, 0, 40)
	for i := range a.CFArrayGetCount(list) {
		if w, ok := a.readWindow(a.CFArrayGetValueAtIndex(list, i), displays); ok {
			windows = append(windows, w)
			if len(windows) == 40 {
				break
			}
		}
	}
	return windows, nil
}

func ListVisibleWindows(displays []v1.DesktopDisplay) (*v1.DesktopWindow, []v1.DesktopWindow, error) {
	a, err := darwinNative()
	if err != nil {
		return nil, nil, err
	}
	windows, err := a.visibleWindows(displays)
	if err != nil {
		return nil, nil, err
	}
	var active *v1.DesktopWindow
	if len(windows) > 0 {
		// Quartz gives front-to-back order. When available, use AX's focused
		// application to skip non-activating windows in front of the key window.
		pid, focused := a.focusedWindow()
		for i := range windows {
			w := &windows[i]
			if pid != 0 && pid != w.PID {
				continue
			}
			if active == nil {
				active = w
			}
			if darwinSameBounds(focused, w.Bounds) {
				active = w
				break
			}
		}
		if active != nil {
			active.Active = true
		}
	}
	if err := a.captureReady(); err != nil {
		return nil, nil, err
	}
	return active, windows, nil
}

func darwinTargetWindow(active *v1.DesktopWindow, windows []v1.DesktopWindow, id, title string) *v1.DesktopWindow {
	title = strings.TrimSpace(title)
	if id == "" && title == "" {
		if active != nil || len(windows) == 0 {
			return active
		}
		return &windows[0]
	}
	return desktopActionWindow(v1.DesktopSnapshot{Windows: windows}, v1.DesktopAction{WindowID: id, WindowTitle: title})
}
