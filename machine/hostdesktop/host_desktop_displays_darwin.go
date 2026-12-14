//go:build darwin

package hostdesktop

import (
	"fmt"
	"math"
	"os"
	"sort"
	"strings"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

type darwinMonitor struct {
	v1.DesktopDisplay
	nativeID uint32
}

// Quartz, AX and the input driver all use the same global top-left point
// coordinates. Only the backing image uses the display mode's pixel scale.
func (a *darwinAPI) monitors() ([]darwinMonitor, error) {
	var ids [64]uint32
	var count uint32
	if code := a.CGGetActiveDisplayList(uint32(len(ids)), &ids[0], &count); code != 0 || count == 0 || count > uint32(len(ids)) {
		return nil, fmt.Errorf("%w: CGGetActiveDisplayList (%d)", ErrDesktopLocked, code)
	}
	monitors := make([]darwinMonitor, 0, count)
	for i, id := range ids[:count] {
		bounds, ok := a.CGDisplayBounds(id).desktop()
		if !ok || id == 0 {
			return nil, fmt.Errorf("%w: invalid bounds for display %d", ErrDesktopLocked, id)
		}
		mode := a.CGDisplayCopyDisplayMode(id)
		if mode == 0 {
			return nil, fmt.Errorf("%w: no mode for display %d", ErrDesktopLocked, id)
		}
		// Compare widths from the same mode, including for rotated displays.
		points, pixels := a.CGDisplayModeGetWidth(mode), a.CGDisplayModeGetPixelWidth(mode)
		a.CFRelease(mode)
		if points == 0 || pixels == 0 {
			return nil, fmt.Errorf("%w: invalid display mode", ErrDesktopLocked)
		}
		scale := float64(pixels) / float64(points)
		// Keep the selected display stable when a neighbour is moved or removed.
		monitors = append(monitors, darwinMonitor{nativeID: id, DesktopDisplay: v1.DesktopDisplay{
			ID: fmt.Sprintf("display-%d", id), Name: fmt.Sprintf("Display %d", id), Primary: i == 0,
			X: bounds.X, Y: bounds.Y, Width: bounds.Width, Height: bounds.Height,
			ScaleFactor: scale, DPI: int(math.Round(72 * scale)),
		}})
	}
	sort.Slice(monitors, func(i, j int) bool {
		l, r := monitors[i], monitors[j]
		if l.Primary != r.Primary {
			return l.Primary
		}
		if l.X != r.X {
			return l.X < r.X
		}
		if l.Y != r.Y {
			return l.Y < r.Y
		}
		return l.nativeID < r.nativeID
	})
	return monitors, nil
}

// A live display can move, rotate or change backing scale between observations.
func (a *darwinAPI) captureDisplay(display v1.DesktopDisplay) (darwinMonitor, error) {
	monitors, err := a.monitors()
	if err != nil {
		return darwinMonitor{}, err
	}
	for _, m := range monitors {
		if strings.HasPrefix(display.ID, strictDisplayPrefix) {
			m.ID = a.strictDisplayID(m.nativeID)
		}
		if m.DesktopDisplay == display {
			return m, nil
		}
	}
	return darwinMonitor{}, errDesktopDisplayChanged
}

func EnumDisplays() ([]v1.DesktopDisplay, error) {
	a, err := darwinNative()
	if err != nil {
		return nil, err
	}
	if err := a.consoleReady(os.Geteuid()); err != nil {
		return nil, err
	}
	monitors, err := a.monitors()
	if err != nil {
		return nil, err
	}
	displays := make([]v1.DesktopDisplay, len(monitors))
	for i := range monitors {
		displays[i] = monitors[i].DesktopDisplay
	}
	return displays, nil
}
