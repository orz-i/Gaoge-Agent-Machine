//go:build windows

package hostdesktop

import (
	"context"
	"errors"
	"fmt"
	"unsafe"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

type hostUIALocator struct {
	WindowHWND, NativeHWND   uintptr
	RuntimeID                []int32
	Path                     []int
	Role, Name, AutomationID string
}

func (w *hostWindowsAccessibility) queryElements(ctx context.Context, query DesktopElementQuery, active *v1.DesktopWindow, windows []v1.DesktopWindow, display v1.DesktopDisplay, fw, fh int) (DesktopAccessibilityResult, error) {
	result := DesktopAccessibilityResult{Info: w.info()}
	if err := query.Validate(); err != nil {
		return result, err
	}
	if isDesktopLocked() {
		return result, ErrDesktopLocked
	}
	hwnd := uiaTargetWindow(query, active, windows)
	if hwnd == 0 {
		return result, ErrDesktopElementNotFound
	}
	result.WindowID = fmt.Sprintf("0x%x", hwnd)
	err := w.call(ctx, func(automation *uiaObject) error {
		root, err := uiaObjectResult(automation, uiaElementFromHandle, hwnd)
		if err != nil {
			return err
		}
		if root == nil {
			return ErrDesktopElementNotFound
		}
		defer uiaFree(root)
		walk := hostUIAWalk{ctx: ctx, query: query, hwnd: hwnd, display: display, fw: fw, fh: fh, result: &result}
		return walk.tree(automation, root)
	})
	return result, err
}

func uiaTargetWindow(query DesktopElementQuery, active *v1.DesktopWindow, windows []v1.DesktopWindow) uintptr {
	if query.WindowID != "" || query.WindowTitle != "" {
		return matchHostWindow(windows, query.WindowID, query.WindowTitle)
	}
	if active != nil {
		return matchHostWindow([]v1.DesktopWindow{*active}, active.ID, "")
	}
	for _, window := range windows {
		if !window.Minimized {
			return matchHostWindow([]v1.DesktopWindow{window}, window.ID, "")
		}
	}
	return 0
}

type hostUIAWalk struct {
	ctx             context.Context
	walker          *uiaObject
	query           DesktopElementQuery
	hwnd            uintptr
	display         v1.DesktopDisplay
	fw, fh, visited int
	result          *DesktopAccessibilityResult
	strictPID       int
}

func (walk *hostUIAWalk) tree(automation, root *uiaObject) error {
	walker, err := uiaObjectResult(automation, uiaControlViewWalker)
	if err != nil {
		return err
	}
	if walker == nil {
		return ErrDesktopAccessibilityUnavailable
	}
	defer uiaFree(walker)
	walk.walker = walker
	return walk.visit(root, nil, "")
}

func (walk *hostUIAWalk) visit(node *uiaObject, path []int, parent string) error {
	if err := walk.ctx.Err(); err != nil {
		return err
	}
	// Filters cannot make scanning an arbitrarily large provider tree unbounded.
	if walk.visited >= 3000 || len(walk.result.Elements) >= walk.query.MaxElements {
		walk.result.Truncated = true
		return nil
	}
	walk.visited++
	if walk.strictPID > 0 {
		if _, err := uiaOwner(node, walk.hwnd, walk.strictPID, len(path) == 0); err != nil {
			return err
		}
	}
	target, err := uiaReadElement(node, walk.hwnd, walk.result.WindowID, path, walk.display, walk.fw, walk.fh)
	if err != nil {
		if len(path) > 0 && uiaSkippableWalkError(err) {
			return nil
		}
		return err
	}
	ref := ""
	if desktopElementMatches(walk.query, target.Element) {
		ref = fmt.Sprintf("e%d", len(walk.result.Elements)+1)
		target.Element.Ref, target.Element.ParentRef = ref, parent
		walk.result.Elements = append(walk.result.Elements, target)
	}
	nextParent := parent
	if ref != "" {
		nextParent = ref
	}
	return walk.children(node, path, nextParent)
}

func uiaSkippableWalkError(err error) bool {
	return errors.Is(err, ErrDesktopElementStale) || errors.Is(err, ErrDesktopActionUnsupported)
}

func (walk *hostUIAWalk) children(node *uiaObject, path []int, parent string) error {
	child, err := uiaObjectResult(walk.walker, uiaFirstChild, uintptr(unsafe.Pointer(node)))
	if err != nil {
		if len(path) > 0 && uiaSkippableWalkError(err) {
			return nil
		}
		return err
	}
	index := 0
	for child != nil {
		if len(path) >= walk.query.MaxDepth || walk.visited >= 3000 || len(walk.result.Elements) >= walk.query.MaxElements {
			walk.result.Truncated = true
			uiaFree(child)
			return nil
		}
		childPath := append(append([]int{}, path...), index)
		if err := walk.visit(child, childPath, parent); err != nil {
			uiaFree(child)
			return err
		}
		next, nextErr := uiaObjectResult(walk.walker, uiaNextSibling, uintptr(unsafe.Pointer(child)))
		uiaFree(child)
		if nextErr != nil {
			if uiaSkippableWalkError(nextErr) {
				return nil
			}
			return nextErr
		}
		child, index = next, index+1
	}
	return nil
}

func uiaReadElement(node *uiaObject, hwnd uintptr, windowID string, path []int, display v1.DesktopDisplay, fw, fh int) (DesktopResolvedElement, error) {
	control, err := uiaInt(node, uiaCurrentControlType)
	if err != nil {
		return DesktopResolvedElement{}, err
	}
	password, err := uiaInt(node, uiaCurrentPassword)
	if err != nil {
		return DesktopResolvedElement{}, err
	} // fail closed before reading any value
	role, platform := uiaRole(control)
	e := v1.DesktopUIElement{WindowID: windowID, Role: role, PlatformRole: platform, Name: uiaString(node, uiaCurrentName, 200), AutomationID: uiaString(node, uiaCurrentAutomationID, 128), Depth: len(path), Password: password != 0}
	e.Enabled, e.Focused, e.Offscreen = uiaBool(node, uiaCurrentEnabled), uiaBool(node, uiaCurrentFocused), uiaBool(node, uiaCurrentOffscreen)
	var rect hostWinRect
	if err := uiaCall(node, uiaCurrentBounds, uintptr(unsafe.Pointer(&rect))); err != nil {
		return DesktopResolvedElement{}, err
	}
	e.Bounds = v1.DesktopRect{X: int(rect.left), Y: int(rect.top), Width: int(rect.right - rect.left), Height: int(rect.bottom - rect.top)}
	e.FrameBounds = desktopFrameBounds(e.Bounds, display, fw, fh)
	e.NormBounds = desktopNormBounds(e.Bounds, display)
	if err := uiaReadPatterns(node, &e); err != nil {
		return DesktopResolvedElement{}, err
	}
	if uiaBool(node, uiaCurrentFocusable) {
		e.Actions = append(e.Actions, "focus")
	}
	var native uintptr
	if err := uiaCall(node, uiaCurrentHWND, uintptr(unsafe.Pointer(&native))); err != nil {
		native = 0
	}
	id, err := uiaRuntimeID(node)
	if err != nil {
		return DesktopResolvedElement{}, err
	}
	locator := hostUIALocator{WindowHWND: hwnd, NativeHWND: native, RuntimeID: id, Path: append([]int{}, path...), Role: e.Role, Name: e.Name, AutomationID: e.AutomationID}
	return DesktopResolvedElement{Element: e, NativeHandle: native, WindowHandle: hwnd, Locator: locator}, nil
}
