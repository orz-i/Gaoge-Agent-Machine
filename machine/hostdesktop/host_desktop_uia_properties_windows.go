//go:build windows

package hostdesktop

import (
	"errors"
	"unsafe"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// ControlType IDs verified in SDK 10.0.26100.0 UIAutomationClient.h.
var hostUIARoles = map[int32]struct{ role, platform string }{
	50000: {DesktopRoleButton, "Button"}, 50001: {DesktopRoleCustom, "Calendar"},
	50002: {DesktopRoleCheckbox, "CheckBox"}, 50003: {DesktopRoleCombobox, "ComboBox"},
	50004: {DesktopRoleTextbox, "Edit"}, 50005: {DesktopRoleLink, "Hyperlink"},
	50006: {DesktopRoleImage, "Image"}, 50007: {DesktopRoleListitem, "ListItem"},
	50008: {DesktopRoleListbox, "List"}, 50009: {DesktopRoleMenu, "Menu"},
	50010: {DesktopRoleMenubar, "MenuBar"}, 50011: {DesktopRoleMenuitem, "MenuItem"},
	50012: {DesktopRoleProgressbar, "ProgressBar"}, 50013: {DesktopRoleRadio, "RadioButton"},
	50014: {DesktopRoleScrollbar, "ScrollBar"}, 50015: {DesktopRoleSlider, "Slider"},
	50016: {DesktopRoleCustom, "Spinner"}, 50017: {DesktopRoleGroup, "StatusBar"},
	50018: {DesktopRoleTablist, "Tab"}, 50019: {DesktopRoleTab, "TabItem"},
	50020: {DesktopRoleText, "Text"}, 50021: {DesktopRoleToolbar, "ToolBar"},
	50022: {DesktopRoleCustom, "ToolTip"}, 50023: {DesktopRoleTree, "Tree"},
	50024: {DesktopRoleTreeitem, "TreeItem"}, 50025: {DesktopRoleCustom, "Custom"},
	50026: {DesktopRoleGroup, "Group"}, 50027: {DesktopRoleCustom, "Thumb"},
	50028: {DesktopRoleTable, "DataGrid"}, 50029: {DesktopRoleRow, "DataItem"},
	50030: {DesktopRoleDocument, "Document"}, 50031: {DesktopRoleSplitbutton, "SplitButton"},
	50032: {DesktopRoleWindow, "Window"}, 50033: {DesktopRolePane, "Pane"},
	50034: {DesktopRoleGroup, "Header"}, 50035: {DesktopRoleCell, "HeaderItem"},
	50036: {DesktopRoleTable, "Table"}, 50037: {DesktopRoleGroup, "TitleBar"},
	50038: {DesktopRoleCustom, "Separator"}, 50039: {DesktopRoleCustom, "SemanticZoom"},
	50040: {DesktopRoleToolbar, "AppBar"},
}

func uiaRole(control int32) (string, string) {
	if role, ok := hostUIARoles[control]; ok {
		return role.role, role.platform
	}
	return DesktopRoleCustom, "Custom"
}

func uiaPattern(node *uiaObject, id int) (*uiaObject, error) {
	iid, ok := uiaPatternInterfaces[id]
	if !ok {
		return nil, ErrDesktopActionUnsupported
	}
	pattern, err := uiaObjectResult(node, uiaGetPatternAs, uintptr(id), uintptr(unsafe.Pointer(&iid)))
	if err != nil {
		return nil, err
	}
	if pattern == nil {
		return nil, ErrDesktopActionUnsupported
	}
	return pattern, nil
}

func uiaReadPatterns(node *uiaObject, element *v1.DesktopUIElement) error {
	for _, id := range []int{uiaInvokePattern, uiaValuePattern, uiaTogglePattern, uiaSelectionPattern, uiaExpandPattern, uiaScrollPattern} {
		pattern, err := uiaPattern(node, id)
		if err != nil && !errors.Is(err, ErrDesktopActionUnsupported) {
			return err
		}
		if pattern != nil {
			uiaReadPattern(pattern, id, element)
			uiaFree(pattern)
		}
	}
	return nil
}

func uiaReadPattern(pattern *uiaObject, id int, e *v1.DesktopUIElement) {
	switch id {
	case uiaInvokePattern:
		e.Actions = append(e.Actions, "invoke")
	case uiaValuePattern:
		readOnly, err := uiaInt(pattern, uiaValueReadOnly)
		e.ReadOnly = err != nil || readOnly != 0
		if !e.Password {
			e.Value = uiaString(pattern, uiaValueCurrent, 200)
		}
		if !e.ReadOnly {
			e.Actions = append(e.Actions, "set_value")
		}
	case uiaTogglePattern:
		e.Actions = append(e.Actions, "toggle")
		if state, err := uiaInt(pattern, uiaToggleCurrent); err == nil && state >= 0 && state <= 2 {
			e.Checked = []string{"off", "on", "mixed"}[state]
		}
	case uiaSelectionPattern:
		e.Actions = append(e.Actions, "select")
		e.Selected = uiaBool(pattern, uiaSelectionCurrent)
	case uiaExpandPattern:
		if state, err := uiaInt(pattern, uiaExpandCurrent); err == nil && state != 3 {
			expanded := state != 0
			e.Expanded = &expanded
			e.Actions = append(e.Actions, "expand", "collapse")
		}
	case uiaScrollPattern:
		e.Actions = append(e.Actions, "scroll")
	}
}
