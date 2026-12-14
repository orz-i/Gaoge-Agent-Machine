//go:build darwin

package hostdesktop

import (
	"context"
	"errors"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// A single mapping drives both the advertised actions and dispatch. Recompute
// it after relocating the element because a control may have become read-only.
type darwinAXCapabilities struct {
	press, toggle, selectByPress    bool
	selectable, writable, focusable bool
	expand                          string
}

func (a *darwinAPI) axCapabilities(node uintptr, n *darwinAXNode) darwinAXCapabilities {
	var c darwinAXCapabilities
	if n.Role == DesktopRoleTextbox || n.PlatformRole == "AXComboBox" {
		c.writable = a.axWritable(node, "AXValue")
		n.ReadOnly = !c.writable
	}
	if !n.Enabled {
		return darwinAXCapabilities{}
	}
	c.press = a.axPressable(node)
	c.toggle = c.press && n.Role == DesktopRoleCheckbox
	c.selectByPress = c.press && (n.Role == DesktopRoleRadio || n.Role == DesktopRoleTab)
	c.selectable = a.axWritable(node, "AXSelected")
	c.focusable = a.axWritable(node, "AXFocused")
	if n.expansion != "" && a.axWritable(node, n.expansion) {
		c.expand = n.expansion
	}
	return c
}

func (c darwinAXCapabilities) actions() []string {
	var names []string
	if c.press {
		names = append(names, "invoke")
	}
	if c.writable {
		names = append(names, "set_value")
	}
	if c.toggle {
		names = append(names, "toggle")
	}
	if c.selectable || c.selectByPress {
		names = append(names, "select")
	}
	if c.expand != "" {
		names = append(names, "expand", "collapse")
	}
	if c.focusable {
		names = append(names, "focus")
	}
	return names
}

func (a *darwinAPI) axDispatch(ctx context.Context, node uintptr, c darwinAXCapabilities, action v1.DesktopAction) error {
	set := func(name string, value uintptr) error {
		return darwinAXError(a.AXUIElementSetAttributeValue(node, a.keys[name], value))
	}
	switch action.Kind {
	case "invoke", "click":
		if !c.press {
			return ErrDesktopActionUnsupported
		}
	case "toggle":
		if !c.toggle {
			return ErrDesktopActionUnsupported
		}
	case "select":
		if c.selectable {
			return set("AXSelected", a.booleanTrue)
		}
		if !c.selectByPress {
			return ErrDesktopActionUnsupported
		}
	case "focus":
		if !c.focusable {
			return ErrDesktopActionUnsupported
		}
		return set("AXFocused", a.booleanTrue)
	case "expand", "collapse":
		if c.expand == "" {
			return ErrDesktopActionUnsupported
		}
		value := a.booleanTrue
		if action.Kind == "collapse" {
			value = a.booleanFalse
		}
		return set(c.expand, value)
	case "set_value", "type":
		if !c.writable {
			return ErrDesktopActionUnsupported
		}
		return a.axSetText(ctx, node, action.Text)
	default:
		return ErrDesktopActionUnsupported
	}
	return darwinAXError(a.AXUIElementPerformAction(node, a.keys["AXPress"]))
}

func (a *darwinAPI) axSetText(ctx context.Context, node uintptr, value string) error {
	text := a.newString(value)
	if text == 0 {
		return ErrDesktopAccessibilityUnavailable
	}
	defer a.CFRelease(text)
	if err := ctx.Err(); err != nil {
		return err
	}
	return darwinAXError(a.AXUIElementSetAttributeValue(node, a.keys["AXValue"], text))
}

func (a *darwinAPI) relocateAX(ctx context.Context, locator darwinAXLocator) (uintptr, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	windows, err := a.visibleWindows(nil)
	if err != nil {
		return 0, err
	}
	current := darwinTargetWindow(nil, windows, locator.window.ID, "")
	if current == nil || current.PID != locator.window.PID {
		return 0, ErrDesktopElementStale
	}
	node, err := a.axWindow(ctx, *current)
	if errors.Is(err, ErrDesktopElementNotFound) {
		return 0, ErrDesktopElementStale
	}
	if err != nil {
		return 0, err
	}
	return a.followAXPath(ctx, node, locator)
}

// Take ownership of node and transfer it down the path, retaining each
// borrowed child before releasing the array that supplied it.
func (a *darwinAPI) followAXPath(ctx context.Context, node uintptr, locator darwinAXLocator) (uintptr, error) {
	for _, index := range locator.path {
		if err := ctx.Err(); err != nil {
			a.CFRelease(node)
			return 0, err
		}
		a.AXUIElementSetMessagingTimeout(node, 0.35)
		list, err := a.axChildren(node, "AXChildren", index, 1)
		a.CFRelease(node)
		if err != nil {
			return 0, err
		}
		if list == 0 {
			return 0, ErrDesktopElementStale
		}
		node = 0
		if a.CFArrayGetCount(list) == 1 {
			child := a.CFArrayGetValueAtIndex(list, 0)
			if a.is(child, a.AXUIElementGetTypeID()) {
				node = a.CFRetain(child)
			}
		}
		a.CFRelease(list)
		if node == 0 {
			return 0, ErrDesktopElementStale
		}
		if locator.strict != nil {
			if err := locator.strict.owns(node, locator.window, false); err != nil {
				a.CFRelease(node)
				return 0, err
			}
		}
	}
	if a.CFHash(node) != locator.hash {
		a.CFRelease(node)
		return 0, ErrDesktopElementStale
	}
	return node, nil
}

func (n darwinAXNode) matches(old v1.DesktopUIElement, loc darwinAXLocator) bool {
	return n.PlatformRole == old.PlatformRole && n.subrole == loc.subrole && n.Password == old.Password &&
		n.Name == old.Name && n.AutomationID == old.AutomationID &&
		(n.AutomationID != "" || n.Bounds == old.Bounds)
}

func (a *darwinAPI) validateAXTarget(node uintptr, target DesktopResolvedElement, loc darwinAXLocator) (darwinAXNode, error) {
	n, err := a.readAXNode(node)
	if err != nil {
		return n, err
	}
	if n.Role == DesktopRoleText && n.Name == "" && !n.Password {
		n.Name, err = a.axValue(node)
		if err != nil {
			return n, err
		}
	}
	if !n.matches(target.Element, loc) {
		return n, ErrDesktopElementStale
	}
	return n, nil
}

func (d hostDarwinAccessibility) performElementAction(ctx context.Context, target DesktopResolvedElement, action v1.DesktopAction) (string, error) {
	return "accessibility", d.performElementActionFenced(ctx, target, action, func(effect func() error) error { return effect() })
}

func (d hostDarwinAccessibility) performElementActionFenced(ctx context.Context, target DesktopResolvedElement, action v1.DesktopAction, dispatch func(func() error) error) error {
	return d.withAXTarget(ctx, target, func(ctx context.Context, node uintptr, n darwinAXNode) error {
		caps := d.api.axCapabilities(node, &n)
		return dispatch(func() error {
			return d.input.batch(ctx, func() error { return d.api.axDispatch(ctx, node, caps, action) })
		})
	})
}

// The pointer path uses cached screen coordinates. Unlike semantic AX actions,
// it must reject even a correctly identified control if its bounds changed.
func (d hostDarwinAccessibility) validatePointerTarget(ctx context.Context, target DesktopResolvedElement) error {
	return d.withAXTarget(ctx, target, func(_ context.Context, _ uintptr, n darwinAXNode) error {
		if n.Bounds != target.Element.Bounds {
			return ErrDesktopElementStale
		}
		return nil
	})
}

func (d hostDarwinAccessibility) withAXTarget(ctx context.Context, target DesktopResolvedElement, use func(context.Context, uintptr, darwinAXNode) error) error {
	loc, ok := target.Locator.(darwinAXLocator)
	if !ok || loc.window.ID == "" || loc.window.ID != target.Element.WindowID {
		return ErrDesktopElementStale
	}
	if d.input == nil {
		return ErrDesktopInputPermissionRequired
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := d.input.prepare(ctx); err != nil {
		return err
	}
	a := d.api
	node, err := a.relocateAX(ctx, loc)
	if err != nil {
		return err
	}
	defer a.CFRelease(node)
	if err := ctx.Err(); err != nil {
		return err
	}
	n, err := a.validateAXTarget(node, target, loc)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return use(ctx, node, n)
}
