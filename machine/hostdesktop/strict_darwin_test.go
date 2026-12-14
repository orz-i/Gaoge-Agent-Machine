//go:build darwin

package hostdesktop

import (
	"errors"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func TestStrictDarwinRetina(t *testing.T) {
	var a darwinAPI
	security := &darwinSecurity{SessionGetInfo: func(_ uint32, id, flags *uint32) int32 {
		*id, *flags = 17, 0x10
		return 0
	}}
	a.CGGetActiveDisplayList = func(_ uint32, id, count *uint32) int32 {
		*id, *count = 9, 1
		return 0
	}
	a.CGDisplayBounds = func(uint32) darwinRect { return darwinRect{-1441, -480, 1441, 901} }
	a.CGDisplayCopyDisplayMode = func(uint32) uintptr { return 1 }
	a.CGDisplayModeGetWidth = func(uintptr) uintptr { return 1441 }
	a.CGDisplayModeGetPixelWidth = func(uintptr) uintptr { return 2882 }
	a.CFRelease = func(uintptr) {}
	a.CGDisplayUnitNumber = func(uint32) uint32 { return 1 }
	a.CGDisplayVendorNumber = func(uint32) uint32 { return 2 }
	a.CGDisplayModelNumber = func(uint32) uint32 { return 3 }
	a.CGDisplaySerialNumber = func(uint32) uint32 { return 4 }
	instance, monitors, err := a.strictMonitors(security)
	if err != nil || instance == "" || len(monitors) != 1 || monitors[0].ScaleFactor != 2 || monitors[0].DPI != 144 {
		t.Fatalf("monitor: %+v %v", monitors, err)
	}
	display := monitors[0]
	if got, err := a.captureDisplay(display); err != nil || got.nativeID != 9 || got.DesktopDisplay != display {
		t.Fatalf("capture source: %+v %v", got, err)
	}
	for _, scale := range []float64{1, 1.5, 2} {
		d := display
		d.ScaleFactor = scale
		driver := hostDarwinDriver{strictFrame: true}
		plan, err := driver.capturePlan(d, nil, d.Width, d.Height)
		if err != nil || plan.source != (darwinRect{0, 0, 1441, 901}) || plan.width != 1441 || plan.height != 901 {
			t.Fatalf("scale %g, plan %+v, %v", scale, plan, err)
		}
		x, y, err := resolveDesktopPoint(1440, 900, "frame", plan.width, plan.height, d)
		if err != nil || x != -1 || y != 420 {
			t.Fatalf("mapped to %d,%d: %v", x, y, err)
		}
	}
	a.CGDisplaySerialNumber = func(uint32) uint32 { return 5 }
	if _, err := a.captureDisplay(display); !errors.Is(err, errDesktopDisplayChanged) {
		t.Fatalf("replaced display: %v", err)
	}
}

func TestStrictDarwinFocusPinLifetime(t *testing.T) {
	var driver strictDarwin
	var refs int
	api := new(darwinAPI)
	api.CFRetain = func(node uintptr) uintptr { refs++; return node }
	api.CFRelease = func(uintptr) { refs-- }
	api.CFEqual = func(a, b uintptr) bool { return a%10 == b%10 }
	ax := &strictAX{darwinAPI: api}
	identity := func(node uintptr, tag *uint64) string {
		id, err := driver.identity(t.Context(), ax, node, darwinAXNode{}, tag)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	first := identity(1, &driver.focusTag)
	if identity(11, &driver.focusTag) != first || identity(2, &driver.focusTag) == first || refs != 1 {
		t.Fatal("focus proof did not track native object equality")
	}
	hit := identity(2, &driver.hitTag)
	if hit == first || refs != 2 {
		t.Fatal("hit and focus did not own independent references")
	}
	driver.discardFocus()
	if refs != 0 || identity(2, &driver.hitTag) == hit {
		t.Fatal("previous hit survived invalidation")
	}
	if err := driver.close(); err != nil || refs != 0 {
		t.Fatalf("close leaked %d references: %v", refs, err)
	}
	if _, err := driver.identity(t.Context(), ax, 2, darwinAXNode{}, &driver.hitTag); !errors.Is(err, ErrClosed) || refs != 0 {
		t.Fatalf("late provider response revived a closed driver: %v", err)
	}
}

func TestStrictDarwinAXOwnership(t *testing.T) {
	// These objects are local CF strings and the messaging table is synthetic.
	a, root, field := darwinTestAXTree(t)
	darwinTestSession(t, a)
	a.CFHash = func(uintptr) uintptr { return 17 } // Equality must survive a hash collision.
	owner, number := int32(500), uint32(9)
	a.AXUIElementGetPid = func(node uintptr, pid *int32) int32 {
		*pid = 500
		if node == field {
			*pid = owner
		}
		return 0
	}
	read := a.AXUIElementCopyAttributeValue
	top := root
	a.AXUIElementCopyAttributeValue = func(node, attr uintptr, out *uintptr) int32 {
		if attr == a.keys["AXWindow"] {
			*out = a.CFRetain(root)
			return 0
		}
		if attr == a.keys["AXTopLevelUIElement"] {
			*out = a.CFRetain(top)
			return 0
		}
		return read(node, attr, out)
	}
	ax := &strictAX{darwinAPI: a, windowNumber: func(node uintptr, out *uint32) int32 {
		if node != root {
			t.Fatal("query did not verify the containing window")
		}
		*out = number
		return 0
	}}
	w := v1.DesktopWindow{ID: "9", PID: 500, Bounds: v1.DesktopRect{X: -300, Y: 75, Width: 120, Height: 30}}
	display := v1.DesktopDisplay{ID: "main", X: -500, Width: 500, Height: 300, ScaleFactor: 2}
	q := v1.DesktopElementQuery{WindowID: w.ID, AutomationID: "search-edit", IncludeTree: true}
	engine := strictDarwinAccessibility{hostDarwinAccessibility: hostDarwinAccessibility{api: a}, ax: ax}
	t.Cleanup(func() {
		if err := engine.close(); err != nil {
			t.Error(err)
		}
	})
	tree, err := engine.strictTree(t.Context(), w, display, q.WithDefaults())
	if err != nil || len(tree.Elements) != 1 || tree.Elements[0].Element.Enabled || len(tree.Elements[0].Element.Actions) != 0 {
		t.Fatalf("absent enabled evidence permitted action: %+v %v", tree.Elements, err)
	}
	// Give the synthetic field explicit enabled evidence. No Quartz input
	// object or listener is installed for a semantic operation.
	readAttributes := a.AXUIElementCopyMultipleAttributeValues
	a.AXUIElementCopyMultipleAttributeValues = func(node, attrs uintptr, opts uint32, out *uintptr) int32 {
		code := readAttributes(node, attrs, opts, out)
		if code != 0 || node != field {
			return code
		}
		values := make([]uintptr, a.CFArrayGetCount(*out))
		for i := range values {
			values[i] = a.CFArrayGetValueAtIndex(*out, i)
			if a.CFArrayGetValueAtIndex(attrs, i) == a.keys["AXEnabled"] {
				values[i] = a.booleanTrue
			}
		}
		a.CFRelease(*out)
		*out = a.CFArrayCreate(0, &values[0], len(values), 0)
		return 0
	}
	tree, err = engine.strictTree(t.Context(), w, display, q.WithDefaults())
	if err != nil || len(tree.Elements) != 1 || !tree.Elements[0].Element.Enabled {
		t.Fatalf("missing writable fixture: %v", err)
	}
	writes := 0
	a.AXUIElementSetAttributeValue = func(node, key, value uintptr) int32 {
		if key != a.keys["AXValue"] || a.CFStringGetLength(value) != 0 {
			t.Fatal("unexpected target, attribute or text")
		}
		if node != field {
			t.Error("write addressed the replacement field")
		}
		writes++
		return 0
	}
	action := v1.DesktopAction{Kind: "set_value", Mode: "accessibility", WindowID: w.ID, Ref: tree.Elements[0].Element.Ref}
	err = engine.strictElement(t.Context(), w, tree.Elements[0], action, runDarwinTestBatch)
	if err != nil || writes != 1 {
		t.Fatalf("AX-only dispatch: count=%d, %v", writes, err)
	}
	err = engine.strictElement(t.Context(), w, tree.Elements[0], action, func(send func() error) error {
		a.AXIsProcessTrusted = func() bool { return false }
		return send()
	})
	if !errors.Is(err, ErrDesktopInputPermissionRequired) || writes != 1 {
		t.Fatalf("trust revoked during dispatch: count=%d, %v", writes, err)
	}
	a.AXIsProcessTrusted = func() bool { return true }
	// Replace the child in place. Role, name, bounds, identifier, action,
	// parent, PID and CFHash are identical. The native element is different.
	replacement := a.newString("replacement-field")
	defer a.CFRelease(replacement)
	children := a.AXUIElementCopyAttributeValues
	attrs := a.AXUIElementCopyMultipleAttributeValues
	writable := a.AXUIElementIsAttributeSettable
	a.AXUIElementCopyAttributeValues = func(node, key uintptr, index, limit int, out *uintptr) int32 {
		if node == root && key == a.keys["AXChildren"] {
			*out = a.CFArrayCreate(0, &replacement, 1, 0)
			return 0
		}
		return children(node, key, index, limit, out)
	}
	a.AXUIElementCopyMultipleAttributeValues = func(node, keys uintptr, opts uint32, out *uintptr) int32 {
		if node == replacement {
			node = field
		}
		return attrs(node, keys, opts, out)
	}
	a.AXUIElementIsAttributeSettable = func(node, key uintptr, allowed *bool) int32 {
		if node == replacement {
			node = field
		}
		return writable(node, key, allowed)
	}
	if err := engine.strictElement(t.Context(), w, tree.Elements[0], action, runDarwinTestBatch); !errors.Is(err, v1.ErrElementStale) || writes != 1 {
		t.Fatalf("accepted same-name replacement with colliding hash: count=%d, %v", writes, err)
	}
	a.AXUIElementCopyAttributeValues = children
	a.AXUIElementCopyMultipleAttributeValues = attrs
	a.AXUIElementIsAttributeSettable = writable
	top = field
	if err := engine.strictElement(t.Context(), w, tree.Elements[0], action, runDarwinTestBatch); !errors.Is(err, v1.ErrElementStale) || writes != 1 {
		t.Fatalf("attached sheet replaced the original top level: count=%d, %v", writes, err)
	}
	top = root
	oldPID := a.AXUIElementGetPid
	a.AXUIElementGetPid = func(uintptr, *int32) int32 { return axAPIDisabled }
	if _, err := engine.strictTree(t.Context(), w, display, q.WithDefaults()); !errors.Is(err, ErrDesktopInputPermissionRequired) || errors.Is(err, v1.ErrElementStale) {
		t.Fatalf("lost AX permission during window identity check: %v", err)
	}
	a.AXUIElementGetPid = oldPID
	owner++
	if _, err := engine.strictTree(t.Context(), w, display, q.WithDefaults()); !errors.Is(err, v1.ErrElementStale) {
		t.Fatalf("foreign child: %v", err)
	}
	owner--
	number++
	if _, err := engine.strictTree(t.Context(), w, display, q.WithDefaults()); !errors.Is(err, v1.ErrElementStale) {
		t.Fatalf("reused window title/bounds: %v", err)
	}
}
