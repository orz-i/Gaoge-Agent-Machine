//go:build windows

package hostdesktop

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"unsafe"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/desktop"
)

// UIA providers may expose an owned top-level popup as a descendant. Reject
// any such boundary, including intermediate nodes omitted by a query filter.
func uiaOwner(node *uiaObject, hwnd uintptr, pid int, root bool) (uintptr, error) {
	owner, err := uiaInt(node, uiaCurrentProcessID)
	if err != nil || int(owner) != pid {
		return 0, errors.Join(v1.ErrElementStale, err)
	}
	var native uintptr
	if err := uiaCall(node, uiaCurrentHWND, uintptr(unsafe.Pointer(&native))); err != nil {
		return 0, errors.Join(v1.ErrElementStale, err)
	}
	if root && native != hwnd || native != 0 && (windowsPID(native) != pid || hostCall(hostUser32, "GetAncestor", native, 2) != hwnd) {
		return 0, v1.ErrElementStale
	}
	if native != hwnd {
		// A virtual dialog with no HWND still represents a new window.
		kind, err := uiaInt(node, uiaCurrentControlType)
		role, _ := uiaRole(kind)
		if err != nil || role == DesktopRoleWindow {
			return 0, errors.Join(v1.ErrElementStale, err)
		}
	}
	return native, nil
}

type strictUIALocator struct {
	hostUIALocator
	started int64
}

func (e *hostWindowsAccessibility) strictTree(ctx context.Context, w v1.DesktopWindow, d v1.DesktopDisplay, q v1.DesktopElementQuery) (DesktopAccessibilityResult, error) {
	result := DesktopAccessibilityResult{WindowID: w.ID, Info: e.info()}
	hwnd, err := strictHWND(w)
	if err != nil {
		return result, err
	}
	started, err := windowsInputProcess(uint32(w.PID))
	if err != nil {
		return result, errors.Join(v1.ErrElementStale, err)
	}
	err = withStrictUIA(ctx, func(automation *uiaObject) error {
		root, err := uiaObjectResult(automation, uiaElementFromHandle, hwnd)
		if err != nil || root == nil {
			return errors.Join(v1.ErrElementStale, err)
		}
		defer uiaFree(root)
		walk := hostUIAWalk{ctx: ctx, query: q, hwnd: hwnd, display: d, fw: d.Width, fh: d.Height, result: &result, strictPID: w.PID}
		return walk.tree(automation, root)
	})
	if err != nil {
		return DesktopAccessibilityResult{}, err
	}
	for i := range result.Elements {
		n := &result.Elements[i]
		loc, ok := n.Locator.(hostUIALocator)
		if !ok || len(loc.RuntimeID) == 0 {
			n.Element.Actions = nil
			continue
		}
		n.Locator = strictUIALocator{loc, started}
	}
	return result, nil
}

func (*hostWindowsAccessibility) strictElement(ctx context.Context, w v1.DesktopWindow, target DesktopResolvedElement, action v1.DesktopAction, dispatch desktop.Dispatch) error {
	loc, ok := target.Locator.(strictUIALocator)
	hwnd, err := strictHWND(w)
	if err != nil || !ok || hwnd != loc.WindowHWND || len(loc.RuntimeID) == 0 || loc.NativeHWND != target.NativeHandle {
		return errors.Join(v1.ErrElementStale, err)
	}
	started, err := windowsInputProcess(uint32(w.PID))
	if err != nil || started != loc.started {
		return errors.Join(v1.ErrElementStale, err)
	}
	return withStrictUIA(ctx, func(automation *uiaObject) error {
		node, err := uiaRelocate(automation, loc.hostUIALocator)
		if err != nil {
			return err
		}
		defer uiaFree(node)
		if err := uiaBelongs(ctx, automation, node, hwnd, w.PID, 0); err != nil {
			return err
		}
		if err := strictUIAMatches(node, target, loc); err != nil {
			return err
		}
		return strictUIASend(ctx, node, action, dispatch)
	})
}

func strictUIAMatches(node *uiaObject, old DesktopResolvedElement, loc strictUIALocator) error {
	id, err := uiaRuntimeID(node)
	if err != nil || !slices.Equal(id, loc.RuntimeID) {
		return errors.Join(v1.ErrElementStale, err)
	}
	var hwnd uintptr
	if err := uiaCall(node, uiaCurrentHWND, uintptr(unsafe.Pointer(&hwnd))); err != nil || hwnd != loc.NativeHWND {
		return errors.Join(v1.ErrElementStale, err)
	}
	controlType, err := uiaInt(node, uiaCurrentControlType)
	role, platform := uiaRole(controlType)
	if err != nil || role != old.Element.Role || platform != old.Element.PlatformRole ||
		uiaString(node, uiaCurrentName, 200) != old.Element.Name || uiaString(node, uiaCurrentAutomationID, 128) != old.Element.AutomationID {
		return errors.Join(v1.ErrElementStale, err)
	}
	r, err := strictUIABounds(node)
	if err != nil || r != old.Element.Bounds {
		return errors.Join(v1.ErrElementStale, err)
	}
	return nil
}

func strictUIABounds(node *uiaObject) (v1.DesktopRect, error) {
	var rect hostWinRect
	if err := uiaCall(node, uiaCurrentBounds, uintptr(unsafe.Pointer(&rect))); err != nil {
		return v1.DesktopRect{}, err
	}
	return v1.DesktopRect{X: int(rect.left), Y: int(rect.top), Width: int(rect.right - rect.left), Height: int(rect.bottom - rect.top)}, nil
}

func uiaEligible(node *uiaObject) error {
	if !uiaBool(node, uiaCurrentEnabled) {
		return v1.ErrElementStale
	}
	for _, slot := range []int{uiaCurrentPassword, uiaCurrentOffscreen} {
		if value, err := uiaInt(node, slot); err != nil || value != 0 {
			return errors.Join(v1.ErrElementStale, err)
		}
	}
	return nil
}

func strictUIASend(ctx context.Context, node *uiaObject, action v1.DesktopAction, dispatch desktop.Dispatch) error {
	if err := uiaEligible(node); err != nil {
		return err
	}
	id := uiaInvokePattern
	if action.Kind == "set_value" {
		id = uiaValuePattern
	} else if action.Kind != "invoke" {
		return ErrDesktopActionUnsupported
	}
	pattern, err := uiaPattern(node, id)
	if err != nil {
		return err
	}
	defer uiaFree(pattern)
	if id == uiaValuePattern {
		if ro, err := uiaInt(pattern, uiaValueReadOnly); err != nil || ro != 0 {
			return errors.Join(v1.ErrElementStale, err)
		}
	}
	if dispatch == nil {
		return ctx.Err()
	}
	return dispatch(func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if isDesktopLocked() {
			return ErrDesktopLocked
		}
		if id == uiaValuePattern {
			return uiaSetValue(pattern, action.Text)
		}
		return uiaCall(pattern, uiaPatternAction)
	})
}

func uiaBelongs(ctx context.Context, automation, node *uiaObject, hwnd uintptr, pid int, expected uintptr) error {
	walker, err := uiaObjectResult(automation, uiaControlViewWalker)
	if err != nil || walker == nil {
		return errors.Join(v1.ErrElementStale, err)
	}
	defer uiaFree(walker)
	uiaRetain(node)
	defer func() { uiaFree(node) }()
	for range 64 {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := uiaOwner(node, hwnd, pid, false)
		if err != nil {
			return err
		}
		// Virtual descendants can have no HWND. Their first native ancestor
		// must agree with the actual foreground queue or WindowFromPoint.
		if h != 0 && expected != 0 {
			if h != expected {
				return v1.ErrElementStale
			}
			expected = 0
		}
		if h == hwnd {
			return nil
		}
		parent, err := uiaObjectResult(walker, uiaParent, uintptr(unsafe.Pointer(node)))
		if err != nil || parent == nil {
			return errors.Join(v1.ErrElementStale, err)
		}
		uiaFree(node)
		node = parent
	}
	return v1.ErrElementStale
}

// GUITHREADINFO is the foreground input queue, including menus and capture.
type windowsGUIThread struct {
	size, flags                               uint32
	active, focus, capture, menu, move, caret uintptr
	rect                                      hostWinRect
}

func windowsFocusQueue(hwnd uintptr, pid int) (uintptr, bool) {
	var q windowsGUIThread
	q.size = uint32(unsafe.Sizeof(q))
	if hostCall(hostUser32, "GetGUIThreadInfo", 0, uintptr(unsafe.Pointer(&q))) == 0 || q.active != hwnd || q.focus == 0 || q.capture != 0 || q.menu != 0 || q.move != 0 || q.flags&0x1e != 0 {
		return 0, false
	}
	return q.focus, hostCall(hostUser32, "GetAncestor", q.focus, 2) == hwnd && windowsPID(q.focus) == pid && hostCall(hostUser32, "IsWindowEnabled", q.focus) != 0
}

func (driver *hostWindowsDriver) inputFocus(ctx context.Context, d v1.DesktopDisplay, w v1.DesktopWindow, t desktop.Target) (string, error) {
	hwnd, err := strictHWND(w)
	if err != nil {
		return "", err
	}
	queue, ok := windowsFocusQueue(hwnd, w.PID)
	if !ok {
		return "", control.ErrStaleObservation
	}
	started, err := windowsInputProcess(uint32(w.PID))
	if err != nil {
		return "", err
	}
	var identity string
	err = withStrictUIA(ctx, func(automation *uiaObject) error {
		var err error
		identity, err = windowsFocusedNode(ctx, automation, hwnd, queue, w, d, t)
		return err
	})
	if err != nil {
		return "", err
	}
	if current, ok := windowsFocusQueue(hwnd, w.PID); !ok || current != queue {
		return "", control.ErrStaleObservation
	}
	if t.Action.Kind != "" {
		driver.mu.Lock()
		defer driver.mu.Unlock()
		if err := driver.checkActivityLocked(); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("%d/%x/%s", started, queue, identity), nil
}

func windowsFocusedNode(ctx context.Context, automation *uiaObject, hwnd, queue uintptr, w v1.DesktopWindow, d v1.DesktopDisplay, t desktop.Target) (string, error) {
	node, err := uiaObjectResult(automation, uiaGetFocusedElement)
	if err != nil || node == nil || !uiaBool(node, uiaCurrentFocused) {
		uiaFree(node)
		return "", errors.Join(control.ErrStaleObservation, err)
	}
	defer uiaFree(node)
	if err := uiaBelongs(ctx, automation, node, hwnd, w.PID, queue); err != nil {
		return "", err
	}
	id, err := uiaRuntimeID(node)
	if err != nil || len(id) == 0 {
		return "", errors.Join(control.ErrStaleObservation, err)
	}
	bounds, err := strictUIABounds(node)
	if err != nil {
		return "", err
	}
	if !strictControlBounds(bounds, w.Bounds, d) {
		return "", control.ErrStaleObservation
	}
	if t.Action.Kind != "" {
		if err := windowsInputEligible(ctx, node, t); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("%v/%v", id, bounds), nil
}

func windowsInputEligible(ctx context.Context, node *uiaObject, t desktop.Target) error {
	for _, vk := range []uintptr{1, 2, 4, 5, 6, 0x10, 0x11, 0x12, 0x5b, 0x5c} {
		if hostCall(hostUser32, "GetAsyncKeyState", vk)&0x8000 != 0 {
			return ErrDesktopHotkeyBlocked
		}
	}
	switch t.Action.Kind {
	case "click":
		return nil // hitTarget checks the destination, which can differ from focus.
	case "type":
		return strictUIASend(ctx, node, v1.DesktopAction{Kind: "set_value"}, nil)
	}
	return uiaEligible(node)
}

func (*hostWindowsDriver) hitTarget(ctx context.Context, w v1.DesktopWindow, x, y int) (string, error) {
	hwnd, err := strictHWND(w)
	if err != nil {
		return "", err
	}
	// POINT is passed by value on both supported 64-bit Windows ABIs.
	point := uintptr(uint64(uint32(x)) | uint64(uint32(y))<<32)
	hit := hostCall(hostUser32, "WindowFromPoint", point)
	if hit == 0 || windowsPID(hit) != w.PID || hostCall(hostUser32, "GetAncestor", hit, 2) != hwnd {
		return "", control.ErrStaleObservation
	}
	var identity string
	err = withStrictUIA(ctx, func(automation *uiaObject) error {
		node, err := uiaObjectResult(automation, uiaElementFromPoint, point)
		if err != nil || node == nil {
			return errors.Join(control.ErrStaleObservation, err)
		}
		defer uiaFree(node)
		if err := uiaBelongs(ctx, automation, node, hwnd, w.PID, hit); err != nil {
			return err
		}
		bounds, err := strictUIABounds(node)
		if err != nil || !containsPoint(bounds, x, y) {
			return errors.Join(control.ErrStaleObservation, err)
		}
		id, err := uiaRuntimeID(node)
		if err != nil || len(id) == 0 {
			return errors.Join(control.ErrStaleObservation, err)
		}
		identity = fmt.Sprintf("%x/%v/%v", hit, id, bounds)
		return uiaEligible(node)
	})
	return identity, err
}
