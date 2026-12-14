//go:build darwin

package hostdesktop

import (
	"fmt"
	"strconv"
	"unsafe"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

type darwinAX struct {
	AXIsProcessTrusted                     func() bool
	AXUIElementCreateSystemWide            func() uintptr
	AXUIElementCreateApplication           func(int32) uintptr
	AXUIElementGetTypeID                   func() uintptr
	AXUIElementGetPid                      func(uintptr, *int32) int32
	AXUIElementSetMessagingTimeout         func(uintptr, float32) int32
	AXUIElementCopyAttributeValue          func(uintptr, uintptr, *uintptr) int32
	AXUIElementCopyAttributeValues         func(uintptr, uintptr, int, int, *uintptr) int32
	AXUIElementCopyMultipleAttributeValues func(uintptr, uintptr, uint32, *uintptr) int32
	AXUIElementSetAttributeValue           func(uintptr, uintptr, uintptr) int32
	AXUIElementIsAttributeSettable         func(uintptr, uintptr, *bool) int32
	AXUIElementCopyActionNames             func(uintptr, *uintptr) int32
	AXUIElementPerformAction               func(uintptr, uintptr) int32
	AXValueGetTypeID                       func() uintptr
	AXValueGetValue                        func(uintptr, uint32, unsafe.Pointer) bool
}

const (
	axIllegalArgument   = -25201
	axInvalidElement    = -25202
	axCannotComplete    = -25204
	axUnsupportedAttr   = -25205
	axUnsupportedAction = -25206
	axNotImplemented    = -25208
	axAPIDisabled       = -25211
	axNoValue           = -25212
)

func darwinAXError(code int32) error {
	switch code {
	case 0:
		return nil
	case axInvalidElement:
		return ErrDesktopElementStale
	case axAPIDisabled:
		return ErrDesktopInputPermissionRequired
	case axUnsupportedAttr, axUnsupportedAction, axIllegalArgument, axNoValue, axNotImplemented:
		return ErrDesktopActionUnsupported
	default:
		return fmt.Errorf("%w: AX error %d", ErrDesktopAccessibilityUnavailable, code)
	}
}

// Returned objects follow the Copy rule. Missing optional attributes are nil.
func (a *darwinAPI) axCopy(node uintptr, name string) (uintptr, error) {
	var ref uintptr
	code := a.AXUIElementCopyAttributeValue(node, a.keys[name], &ref)
	if code == axNoValue || code == axUnsupportedAttr {
		return 0, nil
	}
	return ref, darwinAXError(code)
}

func (a *darwinAPI) axChildren(node uintptr, key string, offset, count int) (uintptr, error) {
	var list uintptr
	code := a.AXUIElementCopyAttributeValues(node, a.keys[key], offset, count, &list)
	if code == axNoValue || code == axUnsupportedAttr || code == axIllegalArgument {
		return 0, nil // includes an empty AXChildren array or stale index
	}
	if code != 0 {
		return 0, darwinAXError(code)
	}
	if list != 0 && !a.is(list, a.CFArrayGetTypeID()) {
		a.CFRelease(list)
		return 0, ErrDesktopAccessibilityUnavailable
	}
	return list, nil
}

func (a *darwinAPI) axBounds(position, size uintptr) v1.DesktopRect {
	var r darwinRect
	typ := a.AXValueGetTypeID()
	if !a.is(position, typ) || !a.is(size, typ) ||
		!a.AXValueGetValue(position, 1, unsafe.Pointer(&r.X)) || // CGPoint
		!a.AXValueGetValue(size, 2, unsafe.Pointer(&r.Width)) { // CGSize
		return v1.DesktopRect{}
	}
	b, _ := r.desktop()
	return b
}

func (a *darwinAPI) axValue(node uintptr) (string, error) {
	value, err := a.axCopy(node, "AXValue")
	if err != nil || value == 0 {
		return "", err
	}
	defer a.CFRelease(value)
	if n, ok := a.number(value); ok {
		return strconv.FormatFloat(n, 'g', -1, 64), nil
	}
	if a.is(value, a.CFBooleanGetTypeID()) {
		return strconv.FormatBool(a.CFBooleanGetValue(value)), nil
	}
	return a.text(value, 200), nil
}

func (a *darwinAPI) axWritable(node uintptr, attr string) bool {
	var writable bool
	return a.AXUIElementIsAttributeSettable(node, a.keys[attr], &writable) == 0 && writable
}

func (a *darwinAPI) axPressable(node uintptr) bool {
	var names uintptr
	if a.AXUIElementCopyActionNames(node, &names) != 0 || names == 0 {
		return false
	}
	defer a.CFRelease(names)
	for i := range min(a.CFArrayGetCount(names), 64) {
		if a.text(a.CFArrayGetValueAtIndex(names, i), 64) == "AXPress" {
			return true
		}
	}
	return false
}

// AXValue is deliberately excluded. Identify secure controls first, even
// when a remote application implements the batch getter only partially.
var darwinAXAttributes = []string{
	"AXRole", "AXSubrole", "AXTitle", "AXDescription", "AXPlaceholderValue", "AXIdentifier",
	"AXPosition", "AXSize", "AXEnabled", "AXFocused", "AXSelected", "AXExpanded", "AXDisclosing", "AXProtectedContent", "AXMinimized",
}

type darwinAXNode struct {
	v1.DesktopUIElement
	subrole      string
	expansion    string
	minimized    bool
	enabledKnown bool
}

func (a *darwinAPI) readAXNode(node uintptr) (darwinAXNode, error) {
	if !a.is(node, a.AXUIElementGetTypeID()) {
		return darwinAXNode{}, ErrDesktopElementStale
	}
	a.AXUIElementSetMessagingTimeout(node, 0.35)
	var values uintptr
	if err := darwinAXError(a.AXUIElementCopyMultipleAttributeValues(node, a.attributes, 0, &values)); err != nil {
		return darwinAXNode{}, err
	}
	if values == 0 {
		return darwinAXNode{}, ErrDesktopElementStale
	}
	defer a.CFRelease(values)
	if a.CFArrayGetCount(values) != len(darwinAXAttributes) {
		return darwinAXNode{}, ErrDesktopAccessibilityUnavailable
	}
	attr, err := a.axAttributes(values)
	if err != nil {
		return darwinAXNode{}, err
	}
	return a.decodeAXNode(attr)
}

func (a *darwinAPI) axAttributes(values uintptr) (map[string]uintptr, error) {
	attr := make(map[string]uintptr, len(darwinAXAttributes))
	for i, name := range darwinAXAttributes {
		v := a.CFArrayGetValueAtIndex(values, i)
		// Unsupported attributes are represented by an AXError or CFNull.
		var code int32
		if a.is(v, a.AXValueGetTypeID()) && a.AXValueGetValue(v, 5, unsafe.Pointer(&code)) {
			if code != axUnsupportedAttr && code != axNoValue && (name == "AXRole" || name == "AXSubrole" || name == "AXProtectedContent") {
				return nil, darwinAXError(code)
			}
			continue
		}
		attr[name] = v
	}
	return attr, nil
}

func (a *darwinAPI) decodeAXNode(attr map[string]uintptr) (darwinAXNode, error) {
	var n darwinAXNode
	n.PlatformRole, n.subrole = a.text(attr["AXRole"], 80), a.text(attr["AXSubrole"], 80)
	if n.PlatformRole == "" {
		return n, ErrDesktopElementStale
	}
	n.Role = darwinAXRole(n.PlatformRole, n.subrole)
	protected, _ := a.boolean(attr["AXProtectedContent"])
	n.Password = protected || n.subrole == "AXSecureTextField" || n.PlatformRole == "AXSecureTextField"
	n.Name = a.text(attr["AXTitle"], 200)
	if n.Name == "" {
		n.Name = a.text(attr["AXDescription"], 200)
	}
	if n.Name == "" {
		n.Name = a.text(attr["AXPlaceholderValue"], 200)
	}
	n.AutomationID = a.text(attr["AXIdentifier"], 128)
	n.Bounds = a.axBounds(attr["AXPosition"], attr["AXSize"])
	enabled, known := a.boolean(attr["AXEnabled"])
	n.enabledKnown = known
	n.Enabled = !known || enabled
	n.Focused, _ = a.boolean(attr["AXFocused"])
	n.Selected, _ = a.boolean(attr["AXSelected"])
	n.minimized, _ = a.boolean(attr["AXMinimized"])
	for _, name := range []string{"AXExpanded", "AXDisclosing"} {
		if expanded, ok := a.boolean(attr[name]); ok {
			n.Expanded, n.expansion = &expanded, name
			break
		}
	}
	return n, nil
}
