//go:build darwin

package hostdesktop

import (
	"context"
	"errors"
	"fmt"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

type hostDarwinAccessibility struct {
	api   *darwinAPI
	input *darwinInput
}

func newHostDesktopAccessibilityDriver(input *darwinInput) hostDesktopAccessibilityDriver {
	api, err := darwinNative()
	if err != nil {
		return unsupportedDesktopAccessibility{}
	}
	return hostDarwinAccessibility{api: api, input: input}
}

func (d hostDarwinAccessibility) info() v1.DesktopAccessibilityInfo {
	return v1.DesktopAccessibilityInfo{Engine: "ax", Supported: d.api != nil && d.api.AXIsProcessTrusted()}
}

func (hostDarwinAccessibility) close() error { return nil }

// A ref can target a non-frontmost window with AX, but the application can
// activate itself. There is no reliable background-only dispatch contract.
func (hostDarwinAccessibility) performBackgroundAction(context.Context, uintptr, *DesktopResolvedElement, v1.DesktopAction, v1.DesktopDisplay, int, int) error {
	return ErrDesktopActionUnsupported
}

var darwinAXRoles = map[string]string{
	"AXWindow": DesktopRoleWindow, "AXSheet": DesktopRoleDialog, "AXDialog": DesktopRoleDialog,
	"AXScrollArea": DesktopRolePane, "AXSplitGroup": DesktopRolePane, "AXDrawer": DesktopRolePane,
	"AXGroup": DesktopRoleGroup, "AXRadioGroup": DesktopRoleGroup,
	"AXButton": DesktopRoleButton, "AXDisclosureTriangle": DesktopRoleButton,
	"AXCheckBox": DesktopRoleCheckbox, "AXSwitch": DesktopRoleCheckbox, "AXRadioButton": DesktopRoleRadio,
	"AXLink": DesktopRoleLink, "AXTextField": DesktopRoleTextbox, "AXTextArea": DesktopRoleTextbox,
	"AXSecureTextField": DesktopRoleTextbox, "AXSearchField": DesktopRoleTextbox,
	"AXComboBox": DesktopRoleCombobox, "AXPopUpButton": DesktopRoleCombobox,
	"AXList": DesktopRoleListbox, "AXListItem": DesktopRoleListitem,
	"AXMenuItem": DesktopRoleMenuitem, "AXMenuBarItem": DesktopRoleMenuitem,
	"AXMenuBar": DesktopRoleMenubar, "AXMenu": DesktopRoleMenu, "AXMenuButton": DesktopRoleSplitbutton,
	"AXTab": DesktopRoleTab, "AXTabGroup": DesktopRoleTablist, "AXOutline": DesktopRoleTree,
	"AXTable": DesktopRoleTable, "AXGrid": DesktopRoleTable, "AXRow": DesktopRoleRow, "AXCell": DesktopRoleCell,
	"AXToolbar": DesktopRoleToolbar, "AXSlider": DesktopRoleSlider, "AXScrollBar": DesktopRoleScrollbar,
	"AXProgressIndicator": DesktopRoleProgressbar, "AXImage": DesktopRoleImage,
	"AXStaticText": DesktopRoleText, "AXHeading": DesktopRoleText,
	"AXWebArea": DesktopRoleDocument, "AXDocument": DesktopRoleDocument,
}

func darwinAXRole(role, subrole string) string {
	switch subrole {
	case "AXDialog", "AXSystemDialog":
		return DesktopRoleDialog
	case "AXOutlineRow":
		return DesktopRoleTreeitem
	case "AXSecureTextField", "AXSearchField":
		return DesktopRoleTextbox
	case "AXSwitch", "AXToggle":
		return DesktopRoleCheckbox
	case "AXTabButton":
		return DesktopRoleTab
	}
	return nonempty(darwinAXRoles[role], DesktopRoleCustom)
}

// Locators are copied Go data. Never retain an AX object in a session ref.
type darwinAXLocator struct {
	window  v1.DesktopWindow
	path    []int
	hash    uintptr
	subrole string
	strict  *strictAX
	serial  uint64
}

func (d hostDarwinAccessibility) queryElements(ctx context.Context, query DesktopElementQuery, active *v1.DesktopWindow, windows []v1.DesktopWindow, display v1.DesktopDisplay, fw, fh int) (result DesktopAccessibilityResult, err error) {
	if err := query.Validate(); err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	a := d.api
	if err := a.captureReady(); err != nil {
		return result, err
	}
	result.Info = d.info()
	if !result.Info.Supported {
		return result, ErrDesktopAccessibilityUnavailable
	}
	// AX can be disabled while messaging an app, before the trust preflight
	// reflects the change. A read has no Input Monitoring requirement.
	defer func() {
		if errors.Is(err, ErrDesktopInputPermissionRequired) {
			result, err = DesktopAccessibilityResult{}, ErrDesktopAccessibilityUnavailable
		}
	}()
	window := darwinTargetWindow(active, windows, query.WindowID, query.WindowTitle)
	if window == nil {
		return result, ErrDesktopElementNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	root, err := a.axWindow(ctx, *window)
	if err != nil {
		return result, err
	}
	defer a.CFRelease(root)
	result.WindowID = window.ID
	walk := darwinAXWalk{api: a, query: query.WithDefaults(), result: &result, window: *window, display: display, fw: fw, fh: fh}
	if err := walk.visit(ctx, root, nil, ""); err != nil {
		return DesktopAccessibilityResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return DesktopAccessibilityResult{}, err
	}
	if err := a.captureReady(); err != nil {
		return DesktopAccessibilityResult{}, err
	}
	if !a.AXIsProcessTrusted() {
		return DesktopAccessibilityResult{}, ErrDesktopAccessibilityUnavailable
	}
	return result, nil
}

type darwinAXWalk struct {
	api             *darwinAPI
	query           DesktopElementQuery
	result          *DesktopAccessibilityResult
	window          v1.DesktopWindow
	display         v1.DesktopDisplay
	fw, fh, visited int
	strict          *strictDarwinAccessibility
}

func (w *darwinAXWalk) full() bool {
	return w.visited >= 3000 || len(w.result.Elements) >= w.query.MaxElements
}

func (w *darwinAXWalk) visit(ctx context.Context, node uintptr, path []int, parent string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	w.visited++
	a := w.api
	if w.strict != nil {
		if err := w.strict.ax.owns(node, w.window, len(path) == 0); err != nil {
			return err
		}
	}
	n, err := a.readAXNode(node)
	if err != nil {
		if len(path) != 0 && (errors.Is(err, ErrDesktopElementStale) || errors.Is(err, ErrDesktopActionUnsupported)) {
			return nil
		}
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if n.readableValue() {
		n.Value, err = a.axValue(node)
		if err != nil {
			return err
		}
		n.applyValue()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if desktopElementMatches(w.query, n.DesktopUIElement) {
		parent = w.appendNode(node, n, path, parent)
	}
	if n.Password { // a secure editor can have static text descendants
		return nil
	}
	return w.children(ctx, node, path, parent)
}

func (w *darwinAXWalk) appendNode(node uintptr, n darwinAXNode, path []int, parent string) string {
	if w.strict != nil && !n.enabledKnown {
		n.Enabled = false
	}
	n.Ref = fmt.Sprintf("e%d", len(w.result.Elements)+1)
	n.Depth, n.ParentRef, n.WindowID = len(path), parent, w.window.ID
	n.FrameBounds = desktopFrameBounds(n.Bounds, w.display, w.fw, w.fh)
	n.NormBounds = desktopNormBounds(n.Bounds, w.display)
	n.Offscreen = n.FrameBounds == nil
	n.Actions = w.api.axCapabilities(node, &n).actions()
	loc := darwinAXLocator{window: w.window, path: append([]int(nil), path...), hash: w.api.CFHash(node), subrole: n.subrole}
	if w.strict != nil && !n.Password && n.Enabled && len(n.Actions) > 0 {
		loc.strict = w.strict.ax
		loc.serial = w.strict.pins.pin(w.api, node, 0)
	}
	w.result.Elements = append(w.result.Elements, DesktopResolvedElement{Element: n.DesktopUIElement, Locator: loc})
	return n.Ref
}

func (w *darwinAXWalk) children(ctx context.Context, node uintptr, path []int, parent string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	a := w.api
	limit := 3001 - w.visited
	if len(path) >= w.query.MaxDepth || w.full() {
		limit = 1
	}
	children, err := a.axChildren(node, "AXChildren", 0, limit)
	if err != nil || children == 0 {
		return err
	}
	defer a.CFRelease(children)
	for i := range a.CFArrayGetCount(children) {
		if len(path) >= w.query.MaxDepth || w.full() {
			w.result.Truncated = true
			break
		}
		child := a.CFArrayGetValueAtIndex(children, i)
		if err := w.visit(ctx, child, append(path, i), parent); err != nil {
			return err
		}
	}
	return nil
}

func (n darwinAXNode) readableValue() bool {
	switch n.Role {
	case DesktopRoleText, DesktopRoleTextbox, DesktopRoleCombobox, DesktopRoleCheckbox, DesktopRoleRadio, DesktopRoleSlider, DesktopRoleProgressbar:
		return !n.Password
	}
	return false
}

func (n *darwinAXNode) applyValue() {
	switch n.Role {
	case DesktopRoleText:
		if n.Name == "" {
			n.Name = n.Value
		}
	case DesktopRoleRadio, DesktopRoleCheckbox:
		switch n.Value {
		case "0", "false":
			n.Checked = "off"
		case "1", "true":
			n.Checked = "on"
		case "2":
			n.Checked = "mixed"
		}
		if n.Role == DesktopRoleRadio {
			n.Selected = n.Selected || n.Checked == "on"
		}
	}
}
