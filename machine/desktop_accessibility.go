package machine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

var (
	ErrDesktopElementNotFound          = errors.New("desktop element was not found")
	ErrDesktopElementStale             = errors.New("desktop element reference is stale; query elements again")
	ErrDesktopActionUnsupported        = errors.New("desktop element action is unsupported")
	ErrDesktopAccessibilityUnavailable = errors.New("desktop accessibility is unavailable")
)

const (
	DesktopRoleWindow      = "window"
	DesktopRolePane        = "pane"
	DesktopRoleGroup       = "group"
	DesktopRoleButton      = "button"
	DesktopRoleCheckbox    = "checkbox"
	DesktopRoleRadio       = "radio"
	DesktopRoleLink        = "link"
	DesktopRoleTextbox     = "textbox"
	DesktopRoleCombobox    = "combobox"
	DesktopRoleListbox     = "listbox"
	DesktopRoleListitem    = "listitem"
	DesktopRoleMenuitem    = "menuitem"
	DesktopRoleMenubar     = "menubar"
	DesktopRoleMenu        = "menu"
	DesktopRoleTab         = "tab"
	DesktopRoleTablist     = "tablist"
	DesktopRoleTree        = "tree"
	DesktopRoleTreeitem    = "treeitem"
	DesktopRoleTable       = "table"
	DesktopRoleRow         = "row"
	DesktopRoleCell        = "cell"
	DesktopRoleToolbar     = "toolbar"
	DesktopRoleSlider      = "slider"
	DesktopRoleScrollbar   = "scrollbar"
	DesktopRoleProgressbar = "progressbar"
	DesktopRoleImage       = "image"
	DesktopRoleText        = "text"
	DesktopRoleDocument    = "document"
	DesktopRoleDialog      = "dialog"
	DesktopRoleSplitbutton = "splitbutton"
	DesktopRoleCustom      = "custom"
)

// DesktopElementQuery bounds a semantic observation of one desktop window.
// Zero limits use depth 6 and 120 elements; the hard limits are 12 and 300.
type DesktopElementQuery struct {
	IncludeTree                                     bool
	WindowID, WindowTitle, Role, Name, AutomationID string
	MaxDepth, MaxElements                           int
}

func (q DesktopElementQuery) WantsElements() bool {
	return q.IncludeTree || q.WindowID != "" || q.WindowTitle != "" || q.hasFilters() || q.MaxDepth > 0 || q.MaxElements > 0
}

func (q DesktopElementQuery) hasFilters() bool {
	return q.Role != "" || q.Name != "" || q.AutomationID != ""
}

// Validate rejects invalid input before any platform calls or defaulting.
func (q DesktopElementQuery) Validate() error {
	for _, field := range []struct {
		value string
		limit int
	}{
		{q.WindowID, 128}, {q.WindowTitle, 1024}, {q.Role, 64}, {q.Name, 1024}, {q.AutomationID, 1024},
	} {
		if !utf8.ValidString(field.value) || len(field.value) > field.limit || strings.ContainsRune(field.value, 0) {
			return errors.New("desktop element filter exceeds bounds or contains invalid text")
		}
	}
	if q.MaxDepth < 0 || q.MaxDepth > 12 || q.MaxElements < 0 || q.MaxElements > 300 {
		return errors.New("desktop element limits must be depth 0..12 and elements 0..300")
	}
	return nil
}

func (q DesktopElementQuery) withDefaults() DesktopElementQuery {
	if q.MaxDepth == 0 {
		q.MaxDepth = 6
	}
	if q.MaxElements == 0 {
		q.MaxElements = 120
	}
	return q
}

// DesktopResolvedElement contains only copied data, never a live OS object.
type DesktopResolvedElement struct {
	Element      v1.DesktopUIElement
	NativeHandle uintptr
	WindowHandle uintptr
	Locator      any
}

type DesktopAccessibilityResult struct {
	Info      v1.DesktopAccessibilityInfo
	WindowID  string
	Elements  []DesktopResolvedElement
	Truncated bool
}

type hostDesktopAccessibilityDriver interface {
	info() v1.DesktopAccessibilityInfo
	queryElements(context.Context, DesktopElementQuery, *v1.DesktopWindow, []v1.DesktopWindow, v1.DesktopDisplay, int, int) (DesktopAccessibilityResult, error)
	performElementAction(context.Context, DesktopResolvedElement, v1.DesktopAction) (string, error)
	performBackgroundAction(context.Context, uintptr, *DesktopResolvedElement, v1.DesktopAction, v1.DesktopDisplay, int, int) error
	close() error
}

// Optional so existing coordinate-only drivers need no accessibility methods.
type hostDesktopAccessibilityProvider interface {
	accessibility() hostDesktopAccessibilityDriver
}

type unsupportedDesktopAccessibility struct{}

func (unsupportedDesktopAccessibility) info() v1.DesktopAccessibilityInfo {
	return v1.DesktopAccessibilityInfo{Supported: false}
}

func (unsupportedDesktopAccessibility) queryElements(context.Context, DesktopElementQuery, *v1.DesktopWindow, []v1.DesktopWindow, v1.DesktopDisplay, int, int) (DesktopAccessibilityResult, error) {
	return DesktopAccessibilityResult{}, ErrDesktopAccessibilityUnavailable
}

func (unsupportedDesktopAccessibility) performElementAction(context.Context, DesktopResolvedElement, v1.DesktopAction) (string, error) {
	return "", ErrDesktopAccessibilityUnavailable
}

func (unsupportedDesktopAccessibility) performBackgroundAction(context.Context, uintptr, *DesktopResolvedElement, v1.DesktopAction, v1.DesktopDisplay, int, int) error {
	return ErrDesktopAccessibilityUnavailable
}
func (unsupportedDesktopAccessibility) close() error { return nil }

func desktopAccessibility(driver hostDesktopDriver) hostDesktopAccessibilityDriver {
	if provider, ok := driver.(hostDesktopAccessibilityProvider); ok {
		if accessibility := provider.accessibility(); accessibility != nil {
			return accessibility
		}
	}
	return unsupportedDesktopAccessibility{}
}

// desktopFrameBounds clips a screen rectangle to the selected captured display.
func desktopFrameBounds(bounds v1.DesktopRect, display v1.DesktopDisplay, fw, fh int) *v1.DesktopRect {
	if display.Width <= 0 || display.Height <= 0 || fw <= 0 || fh <= 0 || bounds.Width <= 0 || bounds.Height <= 0 {
		return nil
	}
	x, y := max(bounds.X, display.X), max(bounds.Y, display.Y)
	right, bottom := min(bounds.X+bounds.Width, display.X+display.Width), min(bounds.Y+bounds.Height, display.Y+display.Height)
	if right <= x || bottom <= y {
		return nil
	}
	fx := int(math.Floor(float64(x-display.X) * float64(fw) / float64(display.Width)))
	fy := int(math.Floor(float64(y-display.Y) * float64(fh) / float64(display.Height)))
	fr := min(fw, int(math.Ceil(float64(right-display.X)*float64(fw)/float64(display.Width))))
	fb := min(fh, int(math.Ceil(float64(bottom-display.Y)*float64(fh)/float64(display.Height))))
	return &v1.DesktopRect{X: fx, Y: fy, Width: fr - fx, Height: fb - fy}
}

func desktopElementMatches(q DesktopElementQuery, element v1.DesktopUIElement) bool {
	return (q.Role == "" || strings.EqualFold(q.Role, element.Role)) &&
		(q.Name == "" || strings.Contains(strings.ToLower(element.Name), strings.ToLower(q.Name))) &&
		(q.AutomationID == "" || q.AutomationID == element.AutomationID)
}

func (d *HostDesktop) invalidateDesktopElements() {
	d.elementsGeneration++
	d.elements = nil
}

func (d *HostDesktop) storeDesktopElements(result DesktopAccessibilityResult) []v1.DesktopUIElement {
	d.invalidateDesktopElements()
	d.elements = make(map[string]DesktopResolvedElement, len(result.Elements))
	d.elementsEpoch, d.elementsRevision = d.controlEpoch, d.displayRevision
	display, hasDisplay := findHostDisplay(d.state.Displays, d.state.DisplayID)
	elements := make([]v1.DesktopUIElement, 0, len(result.Elements))
	for _, target := range result.Elements {
		// Apply privacy at the shared boundary as well as inside each OS engine.
		if target.Element.Password {
			target.Element.Value = ""
		}
		if hasDisplay == nil && target.Element.NormBounds == nil {
			target.Element.NormBounds = desktopNormBounds(target.Element.Bounds, display)
		}
		d.elements[target.Element.Ref] = target
		elements = append(elements, target.Element)
	}
	return cloneDesktopElements(elements)
}

func (d *HostDesktop) resolveDesktopElement(ref string) (*DesktopResolvedElement, error) {
	d.ownerMu.RLock()
	defer d.ownerMu.RUnlock()
	if d.elementsEpoch != d.controlEpoch || d.elementsRevision != d.displayRevision {
		return nil, ErrDesktopElementStale
	}
	target, ok := d.elements[ref]
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrDesktopElementNotFound, ref)
	}
	return &target, nil
}

func cloneDesktopElements(elements []v1.DesktopUIElement) []v1.DesktopUIElement {
	if elements == nil {
		return nil
	}
	result := append([]v1.DesktopUIElement{}, elements...)
	for i := range result {
		e := &result[i]
		e.Actions = append([]string(nil), e.Actions...)
		if e.FrameBounds != nil {
			bounds := *e.FrameBounds
			e.FrameBounds = &bounds
		}
		if e.NormBounds != nil {
			normBounds := *e.NormBounds
			e.NormBounds = &normBounds
		}
		if e.Expanded != nil {
			expanded := *e.Expanded
			e.Expanded = &expanded
		}
	}
	return result
}

func desktopScrollDeltas(action v1.DesktopAction) (int, int) {
	dx, dy := action.DeltaX, action.DeltaY
	switch action.Direction {
	case "up":
		dy = -120
	case "down":
		dy = 120
	case "left":
		dx = -120
	case "right":
		dx = 120
	}
	return dx, dy
}
