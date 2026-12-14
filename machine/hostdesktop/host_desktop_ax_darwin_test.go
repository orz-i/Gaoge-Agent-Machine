//go:build darwin

package hostdesktop

import (
	"context"
	"errors"
	"slices"
	"testing"
	"unsafe"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func TestDarwinWindowIdentity(t *testing.T) {
	window := v1.DesktopWindow{ID: "345", PID: 22, Title: "Notes", ProcessName: "Editor", Bounds: v1.DesktopRect{X: -960, Y: -40, Width: 720, Height: 550}}
	other := window
	other.ID, other.Title = "123", "Other"
	windows := []v1.DesktopWindow{other, window}
	if target := darwinTargetWindow(&other, windows, "345", "Other"); target == nil || *target != window {
		t.Fatalf("id lost precedence over title: %+v", target)
	}
	if target := darwinTargetWindow(nil, windows, "", "noTES"); target == nil || *target != window {
		t.Fatalf("title selection: %+v", target)
	}
	if target := darwinTargetWindow(nil, windows, "stale", "notes"); target != nil {
		t.Fatalf("unknown ID matched %+v", target)
	}
	first := darwinAXNode{DesktopUIElement: v1.DesktopUIElement{Bounds: window.Bounds, Name: "Other"}}
	second := first
	second.Name = "Notes"
	second.Bounds.X++
	if i := darwinWindowMatch(window, []darwinAXNode{first, second}); i != 1 {
		t.Fatalf("overlapping windows matched %d", i)
	}
	if i := darwinWindowMatch(window, []darwinAXNode{second, second}); i != -1 {
		t.Fatalf("ambiguous match selected %d", i)
	}
	second.Bounds.Y += 40
	first.minimized = true
	if i := darwinWindowMatch(window, []darwinAXNode{first, second}); i != -1 {
		t.Fatalf("moved or minimized match selected %d", i)
	}
}

func runDarwinTestBatch(send func() error) error { return send() }

func TestDarwinFocusAXWindow(t *testing.T) {
	a := testDarwinAPI(t)
	const app, win = 51, 55
	var calls []string
	var denial int32
	a.AXUIElementSetAttributeValue = func(node, attr, value uintptr) int32 {
		if value != a.booleanTrue || (node == app && attr != a.keys["AXFrontmost"]) || (node == win && attr != a.keys["AXMain"]) {
			t.Fatal("unexpected AX focus target")
		}
		calls = append(calls, a.text(attr, 30))
		return denial
	}
	a.AXUIElementIsAttributeSettable = func(node, attr uintptr, writable *bool) int32 {
		*writable = node == win && attr == a.keys["AXMain"]
		return 0
	}
	a.AXUIElementPerformAction = func(node, attr uintptr) int32 {
		if node != win {
			t.Fatal("raised wrong window")
		}
		calls = append(calls, a.text(attr, 30))
		return 0
	}
	if err := a.focusAXWindow(t.Context(), app, win, runDarwinTestBatch); err != nil || !slices.Equal(calls, []string{"AXFrontmost", "AXMain", "AXRaise"}) {
		t.Fatalf("focus operations %v, error %v", calls, err)
	}
	calls = nil
	denial = axAPIDisabled
	if err := a.focusAXWindow(t.Context(), app, win, runDarwinTestBatch); !errors.Is(err, ErrDesktopInputPermissionRequired) || len(calls) != 1 {
		t.Fatalf("focus continued after access was denied: %v, %v", calls, err)
	}
}

// Use ordinary, locally created CF strings as synthetic node IDs. All AX
// messaging endpoints are replaced with a small in-memory accessibility tree.
func darwinTestAXTree(t *testing.T) (*darwinAPI, uintptr, uintptr) {
	t.Helper()
	a := testDarwinAPI(t)
	var ax struct {
		AXValueCreate func(uint32, unsafe.Pointer) uintptr
	}
	if err := bindDarwinFunctions("ApplicationServices", &ax); err != nil {
		t.Fatal(err)
	}
	owned := func(v uintptr) uintptr {
		if v == 0 {
			t.Fatal("create synthetic AX value")
		}
		t.Cleanup(func() { a.CFRelease(v) })
		return v
	}
	s := func(text string) uintptr { return owned(a.newString(text)) }
	position, size := [2]float64{-300.25, 75}, [2]float64{120, 30}
	point := owned(ax.AXValueCreate(1, unsafe.Pointer(&position)))
	dimensions := owned(ax.AXValueCreate(2, unsafe.Pointer(&size)))
	root, field, button, password := s("root"), s("field"), s("button"), s("password")
	missing := s("")
	props := map[uintptr]map[string]uintptr{
		root:     {"AXRole": s("AXWindow"), "AXTitle": s("Document")},
		field:    {"AXRole": s("AXTextField"), "AXTitle": s("Search"), "AXIdentifier": s("search-edit")},
		button:   {"AXRole": s("AXCheckBox"), "AXTitle": s("Keep")},
		password: {"AXRole": s("AXTextField"), "AXSubrole": s("AXSecureTextField"), "AXDescription": s("Password")},
	}
	app := s("app")
	a.AXUIElementCreateApplication = func(int32) uintptr { return a.CFRetain(app) }
	a.AXUIElementGetTypeID = a.CFStringGetTypeID
	a.AXUIElementSetMessagingTimeout = func(uintptr, float32) int32 { return 0 }
	a.AXUIElementCopyMultipleAttributeValues = func(node, attrs uintptr, _ uint32, out *uintptr) int32 {
		refs := make([]uintptr, a.CFArrayGetCount(attrs))
		for i := range refs {
			key := a.text(a.CFArrayGetValueAtIndex(attrs, i), 80)
			switch key {
			case "AXValue":
				t.Fatal("AXValue must not be requested before checking security attributes")
			case "AXPosition":
				refs[i] = point
			case "AXSize":
				refs[i] = dimensions
			default:
				refs[i] = props[node][key]
			}
			if refs[i] == 0 {
				refs[i] = missing
			}
		}
		*out = a.CFArrayCreate(0, &refs[0], len(refs), 0)
		return 0
	}
	a.AXUIElementCopyAttributeValue = func(node, key uintptr, out *uintptr) int32 {
		if key != a.keys["AXValue"] || node == password {
			t.Fatalf("unexpected AX read for %v", node)
		}
		if node == button {
			*out = a.CFRetain(a.booleanTrue)
		} else {
			*out = a.newString("汉字😀")
		}
		return 0
	}
	a.AXUIElementCopyAttributeValues = func(node, key uintptr, index, limit int, out *uintptr) int32 {
		if node == app && key == a.keys["AXWindows"] {
			*out = a.CFArrayCreate(0, &root, 1, 0)
			return 0
		}
		if node == password {
			t.Fatal("secure descendant enumeration")
		}
		if node != root {
			return axUnsupportedAttr
		}
		children := []uintptr{field, password, button}
		*out = a.CFArrayCreate(0, &children[index], min(limit, len(children)-index), 0)
		return 0
	}
	a.AXUIElementCopyActionNames = func(node uintptr, out *uintptr) int32 {
		if node != button {
			return axUnsupportedAction
		}
		press := a.keys["AXPress"]
		*out = a.CFArrayCreate(0, &press, 1, 0)
		return 0
	}
	a.AXUIElementIsAttributeSettable = func(node, key uintptr, writable *bool) int32 {
		*writable = node == field && (key == a.keys["AXValue"] || key == a.keys["AXFocused"])
		return 0
	}
	a.AXUIElementPerformAction = func(uintptr, uintptr) int32 { t.Error("unexpected AX action"); return axCannotComplete }
	a.AXUIElementSetAttributeValue = func(uintptr, uintptr, uintptr) int32 { t.Error("unexpected AX write"); return axCannotComplete }
	return a, root, field
}

func TestDarwinAXTree(t *testing.T) {
	a, root, field := darwinTestAXTree(t)
	query := func(q DesktopElementQuery) DesktopAccessibilityResult {
		var result DesktopAccessibilityResult
		w := darwinAXWalk{
			api: a, result: &result, query: q.WithDefaults(), fw: 500, fh: 250,
			window: v1.DesktopWindow{ID: "9", PID: 500}, display: v1.DesktopDisplay{X: -1000, Width: 1000, Height: 500},
		}
		if err := w.visit(context.Background(), root, nil, ""); err != nil {
			t.Fatal(err)
		}
		return result
	}
	result := query(DesktopElementQuery{})
	if result.Truncated || len(result.Elements) != 4 {
		t.Fatalf("tree size: %+v", result)
	}
	edit := result.Elements[1].Element
	if edit.Role != DesktopRoleTextbox || edit.ParentRef != "e1" || edit.Value != "汉字😀" || edit.Bounds.X != -300 || edit.FrameBounds == nil || edit.FrameBounds.X != 350 || edit.NormBounds == nil || edit.NormBounds.X != 700 || !slices.Contains(edit.Actions, "set_value") {
		t.Fatalf("editor: %+v", edit)
	}
	secure := result.Elements[2].Element
	if !secure.Password || secure.Value != "" || secure.Name != "Password" || !secure.ReadOnly {
		t.Fatalf("secure editor: %+v", secure)
	}
	check := result.Elements[3].Element
	if check.Checked != "on" || !slices.Contains(check.Actions, "toggle") {
		t.Fatalf("checkbox: %+v", check)
	}
	filtered := query(DesktopElementQuery{Role: "textbox", AutomationID: "search-edit", Name: "arc"})
	if len(filtered.Elements) != 1 || filtered.Elements[0].Element.ParentRef != "" || filtered.Elements[0].Element.Ref != "e1" || filtered.Elements[0].Element.Depth != 1 {
		t.Fatalf("filtered editor: %+v", filtered)
	}
	if limited := query(DesktopElementQuery{MaxElements: 2}); len(limited.Elements) != 2 || !limited.Truncated {
		t.Fatalf("limit: %+v", limited)
	}
	loc, ok := result.Elements[1].Locator.(darwinAXLocator)
	if !ok || !slices.Equal(loc.path, []int{0}) {
		t.Fatalf("path overwritten by next siblings: %v", loc.path)
	}
	resolved, err := a.followAXPath(t.Context(), a.CFRetain(root), loc)
	if err != nil || resolved != field {
		t.Fatalf("failed to resolve the original element: %v", err)
	}
	a.CFRelease(resolved)
	loc.path = []int{2}
	if _, err := a.followAXPath(t.Context(), a.CFRetain(root), loc); !errors.Is(err, ErrDesktopElementStale) {
		t.Fatalf("different child at the same index returned %v", err)
	}
	n := darwinAXNode{DesktopUIElement: edit}
	if !n.matches(edit, loc) {
		t.Fatal("existing element became stale")
	}
	n.AutomationID = "new-control"
	if n.matches(edit, loc) {
		t.Fatal("stale reference accepted for a different control")
	}
}

func TestDarwinAXSemanticDispatch(t *testing.T) {
	a := testDarwinAPI(t)
	var got string
	a.AXUIElementPerformAction = func(_, name uintptr) int32 { got = a.text(name, 64); return 0 }
	a.AXUIElementSetAttributeValue = func(_, name, value uintptr) int32 {
		got = a.text(name, 64)
		switch value {
		case a.booleanTrue:
			got += "=true"
		case a.booleanFalse:
			got += "=false"
		default:
			got += "=" + a.text(value, 64)
		}
		return 0
	}
	c := darwinAXCapabilities{press: true, toggle: true, writable: true, selectable: true, focusable: true, expand: "AXDisclosing"}
	for kind, want := range map[string]string{
		"invoke": "AXPress", "toggle": "AXPress", "select": "AXSelected=true", "focus": "AXFocused=true",
		"expand": "AXDisclosing=true", "collapse": "AXDisclosing=false", "set_value": "AXValue=α\x00😀汉字",
	} {
		got = ""
		action := v1.DesktopAction{Kind: kind, Text: "α\x00😀汉字"}
		if err := a.axDispatch(t.Context(), 1, c, action); err != nil || got != want {
			t.Fatalf("%s dispatched %q: %v", kind, got, err)
		}
		got = ""
		if err := a.axDispatch(t.Context(), 1, darwinAXCapabilities{}, action); !errors.Is(err, ErrDesktopActionUnsupported) || got != "" {
			t.Fatalf("unavailable %s dispatched %q: %v", kind, got, err)
		}
	}
	if err := a.axDispatch(t.Context(), 1, c, v1.DesktopAction{Kind: "set_value"}); err != nil || got != "AXValue=" {
		t.Fatalf("clearing a value: %q, %v", got, err)
	}
	for code, kind := range map[int32]error{axAPIDisabled: ErrDesktopInputPermissionRequired, axInvalidElement: ErrDesktopElementStale, axCannotComplete: ErrDesktopAccessibilityUnavailable, axUnsupportedAttr: ErrDesktopActionUnsupported} {
		if err := darwinAXError(code); !errors.Is(err, kind) {
			t.Fatalf("AX error %d classified as %v", code, err)
		}
	}
}
