//go:build darwin

package hostdesktop

import (
	"context"
	"errors"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/desktop"
)

type strictDarwinAccessibility struct {
	hostDarwinAccessibility
	ax   *strictAX
	pins strictAXPins
}

func (e *strictDarwinAccessibility) discardTree() { e.pins.clear(false) }

func (e *strictDarwinAccessibility) close() error {
	e.pins.clear(true)
	return nil
}

// A disabled AX API is a permission loss even when discovered during lookup.
// Do not label it element_stale, which would hide the permission diagnostic.
func staleAXTarget(err error) error {
	if errors.Is(strictError(err), desktop.ErrEvidenceLost) {
		return err
	}
	return errors.Join(v1.ErrElementStale, err)
}

// Check the window the element actually belongs to. An AXChildren edge can
// lead to an auxiliary window, a sheet or a remote view in a different PID.
func (a *strictAX) owns(node uintptr, w v1.DesktopWindow, root bool) error {
	win := node
	if !root {
		owner, err := a.pid(node)
		if err != nil || owner != w.PID {
			return staleAXTarget(err)
		}
		win, err = a.required(node, "AXWindow")
		if err != nil {
			return err
		}
		defer a.CFRelease(win)
		// An attached sheet can name the parent as AXWindow but report a
		// different top level. Never inherit the parent's authorization.
		top, err := a.required(node, "AXTopLevelUIElement")
		if err != nil {
			return err
		}
		defer a.CFRelease(top)
		if !a.CFEqual(top, win) {
			return v1.ErrElementStale
		}
	}
	pid, id, err := a.identity(win)
	if err != nil || pid != w.PID || id != w.ID {
		return staleAXTarget(err)
	}
	return nil
}

func (a *strictAX) root(ctx context.Context, w v1.DesktopWindow) (uintptr, error) {
	if err := a.captureReady(); err != nil {
		return 0, err
	}
	if !a.AXIsProcessTrusted() {
		return 0, ErrDesktopInputPermissionRequired
	}
	app := a.AXUIElementCreateApplication(int32(w.PID))
	if app == 0 {
		return 0, v1.ErrElementStale
	}
	defer a.CFRelease(app)
	a.AXUIElementSetMessagingTimeout(app, 0.35)
	list, err := a.axChildren(app, "AXWindows", 0, 129)
	if err != nil || list == 0 {
		return 0, staleAXTarget(err)
	}
	defer a.CFRelease(list)
	return a.matchRoot(ctx, w, list)
}

func (a *strictAX) matchRoot(ctx context.Context, w v1.DesktopWindow, list uintptr) (uintptr, error) {
	if a.CFArrayGetCount(list) > 128 {
		return 0, v1.ErrElementStale
	}
	var root uintptr
	for i := range a.CFArrayGetCount(list) {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		win := a.CFArrayGetValueAtIndex(list, i)
		if err := a.owns(win, w, true); err == nil {
			if root != 0 {
				return 0, v1.ErrElementStale
			}
			root = win
		} else if errors.Is(strictError(err), desktop.ErrEvidenceLost) {
			return 0, err
		}
	}
	if root == 0 {
		return 0, v1.ErrElementStale
	}
	n, err := a.readAXNode(root)
	if err != nil || n.minimized || !darwinSameBounds(n.Bounds, w.Bounds) {
		return 0, staleAXTarget(err)
	}
	return a.CFRetain(root), nil
}

func (e *strictDarwinAccessibility) strictTree(ctx context.Context, w v1.DesktopWindow, d v1.DesktopDisplay, q v1.DesktopElementQuery) (DesktopAccessibilityResult, error) {
	e.discardTree()
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	root, err := e.ax.root(ctx, w)
	if err != nil {
		return DesktopAccessibilityResult{}, err
	}
	defer e.api.CFRelease(root)
	result := DesktopAccessibilityResult{WindowID: w.ID, Info: e.info()}
	walk := darwinAXWalk{api: e.api, strict: e, query: q, result: &result, window: w, display: d, fw: d.Width, fh: d.Height}
	if err := walk.visit(ctx, root, nil, ""); err != nil {
		e.discardTree()
		return DesktopAccessibilityResult{}, err
	}
	return result, ctx.Err()
}

// This path never prepares a Quartz input source or attempts to raise a
// window. Only the checked AXPress or AXValue setter runs under dispatch.
func (e *strictDarwinAccessibility) strictElement(ctx context.Context, w v1.DesktopWindow, target DesktopResolvedElement, action v1.DesktopAction, dispatch desktop.Dispatch) error {
	loc, ok := target.Locator.(darwinAXLocator)
	if !ok || loc.strict != e.ax || loc.window != w || action.WindowID != w.ID {
		return v1.ErrElementStale
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	root, err := e.ax.root(ctx, w)
	if err != nil {
		return err
	}
	node, err := e.api.followAXPath(ctx, root, loc)
	if err != nil {
		return err
	}
	defer e.api.CFRelease(node)
	if !e.pins.matches(loc.serial, node) {
		return v1.ErrElementStale
	}
	n, err := e.api.validateAXTarget(node, target, loc)
	if err != nil || !n.enabledKnown || !n.Enabled || n.Password || n.Bounds != target.Element.Bounds {
		return staleAXTarget(err)
	}
	return e.ax.send(ctx, node, n, action, dispatch)
}

func (a *strictAX) send(ctx context.Context, node uintptr, n darwinAXNode, action v1.DesktopAction, dispatch desktop.Dispatch) error {
	caps := a.axCapabilities(node, &n)
	allowed := action.Kind == "invoke" && caps.press || action.Kind == "set_value" && caps.writable
	if !allowed {
		return v1.ErrElementStale
	}
	if dispatch == nil {
		return ctx.Err()
	}
	return dispatch(func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := a.captureReady(); err != nil {
			return err
		}
		if !a.AXIsProcessTrusted() {
			return ErrDesktopInputPermissionRequired
		}
		return a.axDispatch(ctx, node, caps, action)
	})
}
