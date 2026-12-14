//go:build darwin

package hostdesktop

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func (a *darwinAPI) focusedWindow() (int, v1.DesktopRect) {
	if !a.AXIsProcessTrusted() {
		return 0, v1.DesktopRect{}
	}
	system := a.AXUIElementCreateSystemWide()
	if system == 0 {
		return 0, v1.DesktopRect{}
	}
	defer a.CFRelease(system)
	app, err := a.axCopy(system, "AXFocusedApplication")
	if err != nil || app == 0 {
		return 0, v1.DesktopRect{}
	}
	defer a.CFRelease(app)
	var pid int32
	if !a.is(app, a.AXUIElementGetTypeID()) || a.AXUIElementGetPid(app, &pid) != 0 {
		return 0, v1.DesktopRect{}
	}
	a.AXUIElementSetMessagingTimeout(app, 0.2)
	win, err := a.axCopy(app, "AXFocusedWindow")
	if err != nil || win == 0 {
		return int(pid), v1.DesktopRect{}
	}
	defer a.CFRelease(win)
	n, err := a.readAXNode(win)
	if err != nil {
		return int(pid), v1.DesktopRect{}
	}
	return int(pid), n.Bounds
}

func darwinSameBounds(a, b v1.DesktopRect) bool {
	near := func(x, y int) bool { return math.Abs(float64(x)-float64(y)) <= 2 }
	return a.Width > 0 && a.Height > 0 && b.Width > 0 && b.Height > 0 &&
		near(a.X, b.X) && near(a.Y, b.Y) && near(a.Width, b.Width) && near(a.Height, b.Height)
}

// AX does not expose CGWindowID publicly. Match within the owning process
// using global point bounds and disambiguate overlapping windows by title.
func darwinWindowMatch(target v1.DesktopWindow, candidates []darwinAXNode) int {
	best, score := -1, 0
	for i, c := range candidates {
		if c.minimized || !darwinSameBounds(c.Bounds, target.Bounds) {
			continue
		}
		s := 1
		if target.Title != "" && c.Name == target.Title {
			s++
		}
		if s > score {
			best, score = i, s
		} else if s == score {
			best = -1
		}
	}
	return best
}

// Returns an owned AXUIElementRef. Refuse ambiguous or partial results so a
// stale snapshot can never silently select another window of the same app.
func (a *darwinAPI) axWindow(ctx context.Context, target v1.DesktopWindow) (uintptr, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if target.PID <= 0 || target.PID > math.MaxInt32 {
		return 0, ErrDesktopElementNotFound
	}
	app := a.AXUIElementCreateApplication(int32(target.PID))
	if app == 0 {
		return 0, ErrDesktopAccessibilityUnavailable
	}
	defer a.CFRelease(app)
	a.AXUIElementSetMessagingTimeout(app, 0.5)
	const maxWindows = 128
	list, err := a.axChildren(app, "AXWindows", 0, maxWindows+1)
	if err != nil {
		return 0, err
	}
	if list == 0 {
		return 0, ErrDesktopElementNotFound
	}
	defer a.CFRelease(list)
	count := a.CFArrayGetCount(list)
	if count > maxWindows {
		return 0, ErrDesktopAccessibilityUnavailable
	}
	candidates := make([]darwinAXNode, count)
	for i := range candidates {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		node := a.CFArrayGetValueAtIndex(list, i)
		candidates[i], err = a.readAXNode(node)
		if err != nil {
			return 0, err
		}
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	index := darwinWindowMatch(target, candidates)
	if index < 0 {
		return 0, ErrDesktopElementNotFound
	}
	return a.CFRetain(a.CFArrayGetValueAtIndex(list, index)), nil
}

func FocusWindow(windowID, titleSubstring string) error {
	if windowID == "" && strings.TrimSpace(titleSubstring) == "" {
		return ErrDesktopElementNotFound
	}
	// Standalone callers also need an active takeover listener. Use the same
	// session path, including cancellation and cleanup, as an ordinary action.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	d, err := StartHostDesktop(ctx, HostDesktopOptions{})
	if err != nil {
		return err
	}
	_, err = d.runDesktopAction(ctx, "agent", v1.DesktopAction{Kind: "focus_window", WindowID: windowID, WindowTitle: titleSubstring})
	return errors.Join(err, d.Close())
}

func (a *darwinAPI) focusWindow(ctx context.Context, windowID, titleSubstring string, batch darwinInputBatches) error {
	if windowID == "" && strings.TrimSpace(titleSubstring) == "" {
		return ErrDesktopElementNotFound
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	windows, err := a.visibleWindows(nil)
	if err != nil {
		return err
	}
	target := darwinTargetWindow(nil, windows, windowID, titleSubstring)
	if target == nil {
		return ErrDesktopElementNotFound
	}
	win, err := a.axWindow(ctx, *target)
	if err != nil {
		return err
	}
	defer a.CFRelease(win)
	app := a.AXUIElementCreateApplication(int32(target.PID))
	if app == 0 {
		return ErrDesktopElementStale
	}
	defer a.CFRelease(app)
	a.AXUIElementSetMessagingTimeout(app, 0.5)
	return a.focusAXWindow(ctx, app, win, batch)
}

func (a *darwinAPI) focusAXWindow(ctx context.Context, app, win uintptr, batch darwinInputBatches) error {
	set := func(node uintptr, name string) error {
		return batch(func() error { return darwinAXError(a.AXUIElementSetAttributeValue(node, a.keys[name], a.booleanTrue)) })
	}
	if err := set(app, "AXFrontmost"); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.axWritable(win, "AXMain") {
		if err := set(win, "AXMain"); err != nil {
			return err
		}
	}
	return batch(func() error { return darwinAXError(a.AXUIElementPerformAction(win, a.keys["AXRaise"])) })
}
