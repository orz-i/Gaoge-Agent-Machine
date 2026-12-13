//go:build windows

package hostdesktop

import (
	"context"
	"errors"
	"unsafe"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func (w *hostWindowsAccessibility) performElementAction(ctx context.Context, target DesktopResolvedElement, action v1.DesktopAction) (string, error) {
	if isDesktopLocked() {
		return "accessibility", ErrDesktopLocked
	}
	locator, ok := target.Locator.(hostUIALocator)
	if !ok {
		return "accessibility", ErrDesktopElementStale
	}
	err := w.call(ctx, func(automation *uiaObject) error {
		node, err := uiaRelocate(automation, locator)
		if err != nil {
			return err
		}
		defer uiaFree(node)
		if err := ctx.Err(); err != nil {
			return err
		}
		if isDesktopLocked() {
			return ErrDesktopLocked
		}
		return uiaElementAction(node, action)
	})
	return "accessibility", err
}

func uiaRelocate(automation *uiaObject, locator hostUIALocator) (*uiaObject, error) {
	if hostCall(hostUser32, "IsWindow", locator.WindowHWND) == 0 {
		return nil, ErrDesktopElementStale
	}
	root, err := uiaObjectResult(automation, uiaElementFromHandle, locator.WindowHWND)
	if err != nil {
		return nil, err
	}
	if root == nil {
		return nil, ErrDesktopElementStale
	}
	defer uiaFree(root)
	if len(locator.RuntimeID) > 0 {
		condition, err := uiaRuntimeCondition(automation, locator.RuntimeID)
		if err != nil {
			return nil, err
		}
		defer uiaFree(condition)
		found, err := uiaObjectResult(root, uiaFindFirst, uiaTreeSubtree, uintptr(unsafe.Pointer(condition)))
		if err != nil {
			return nil, err
		}
		if found == nil {
			return nil, ErrDesktopElementStale
		}
		return found, nil
	}
	return uiaRelocatePath(automation, root, locator)
}

func uiaRelocatePath(automation, root *uiaObject, locator hostUIALocator) (*uiaObject, error) {
	walker, err := uiaObjectResult(automation, uiaControlViewWalker)
	if err != nil {
		return nil, err
	}
	if walker == nil {
		return nil, ErrDesktopElementStale
	}
	defer uiaFree(walker)
	// Take an owned reference even for the root-only path.
	uiaRetain(root)
	node := root
	for _, index := range locator.Path {
		child, childErr := uiaPathChild(walker, node, index)
		uiaFree(node)
		if childErr != nil {
			return nil, childErr
		}
		if child == nil {
			return nil, ErrDesktopElementStale
		}
		node = child
	}
	control, err := uiaInt(node, uiaCurrentControlType)
	role, _ := uiaRole(control)
	if err != nil || role != locator.Role || uiaString(node, uiaCurrentName, 200) != locator.Name || uiaString(node, uiaCurrentAutomationID, 128) != locator.AutomationID {
		uiaFree(node)
		return nil, ErrDesktopElementStale
	}
	return node, nil
}

func uiaPathChild(walker, parent *uiaObject, index int) (*uiaObject, error) {
	child, err := uiaObjectResult(walker, uiaFirstChild, uintptr(unsafe.Pointer(parent)))
	for i := 0; i < index && child != nil && err == nil; i++ {
		next, nextErr := uiaObjectResult(walker, uiaNextSibling, uintptr(unsafe.Pointer(child)))
		uiaFree(child)
		child, err = next, nextErr
	}
	return child, err
}

func uiaElementAction(node *uiaObject, action v1.DesktopAction) error {
	switch action.Kind {
	case "focus":
		if !uiaBool(node, uiaCurrentFocusable) {
			return ErrDesktopActionUnsupported
		}
		return uiaCall(node, uiaSetFocus)
	case "click":
		return uiaClick(node)
	case "invoke":
		return uiaSimpleAction(node, uiaInvokePattern, uiaPatternAction)
	case "toggle":
		return uiaSimpleAction(node, uiaTogglePattern, uiaPatternAction)
	case "select":
		return uiaSimpleAction(node, uiaSelectionPattern, uiaPatternAction)
	case "expand":
		return uiaSimpleAction(node, uiaExpandPattern, uiaPatternAction)
	case "collapse":
		return uiaSimpleAction(node, uiaExpandPattern, uiaCollapse)
	case "type", "set_value":
		return uiaWriteValue(node, action.Text)
	case "scroll":
		return uiaScroll(node, action)
	default:
		return ErrDesktopActionUnsupported
	}
}

func uiaSimpleAction(node *uiaObject, id, slot int) error {
	pattern, err := uiaPattern(node, id)
	if err != nil {
		return err
	}
	defer uiaFree(pattern)
	return uiaCall(pattern, slot)
}

func uiaWriteValue(node *uiaObject, text string) error {
	pattern, err := uiaPattern(node, uiaValuePattern)
	if err != nil {
		return err
	}
	defer uiaFree(pattern)
	ro, err := uiaInt(pattern, uiaValueReadOnly)
	if err != nil {
		return err
	}
	if ro != 0 {
		return ErrDesktopActionUnsupported
	}
	return uiaSetValue(pattern, text)
}

func uiaClick(node *uiaObject) error {
	for _, id := range []int{uiaInvokePattern, uiaTogglePattern, uiaSelectionPattern} {
		if err := uiaSimpleAction(node, id, uiaPatternAction); !errors.Is(err, ErrDesktopActionUnsupported) {
			return err
		}
	}
	pattern, err := uiaPattern(node, uiaExpandPattern)
	if err != nil {
		return err
	}
	defer uiaFree(pattern)
	state, err := uiaInt(pattern, uiaExpandCurrent)
	if err != nil {
		return err
	}
	if state == 3 {
		return ErrDesktopActionUnsupported
	}
	if state == 0 {
		return uiaCall(pattern, uiaPatternAction)
	}
	return uiaCall(pattern, uiaCollapse)
}

func uiaScroll(node *uiaObject, action v1.DesktopAction) error {
	pattern, err := uiaPattern(node, uiaScrollPattern)
	if err != nil {
		return err
	}
	defer uiaFree(pattern)
	dx, dy := desktopScrollDeltas(action)
	amount := func(delta int) uintptr {
		if delta < 0 {
			return 1
		} // ScrollAmount_SmallDecrement
		if delta > 0 {
			return 4
		} // ScrollAmount_SmallIncrement
		return 2 // ScrollAmount_NoAmount
	}
	return uiaCall(pattern, uiaPatternAction, amount(dx), amount(dy))
}
