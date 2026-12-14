package hostdesktop

import (
	"context"
	"errors"
	"slices"
	"strings"
	"unicode"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/desktop"
)

func (a *strictHost) sharedFocus(ctx context.Context, target desktop.Target, visible []v1.DesktopWindow) (string, error) {
	w := a.snapshot.ActiveWindow
	if w == nil || w.Elevated {
		if target.Action.Kind == "" {
			return "", nil // A frame is still observable, but cannot authorize input.
		}
		return "", control.ErrStaleObservation
	}
	focus, err := a.native.inputFocus(ctx, a.display, *w, target)
	if err != nil {
		return unavailableFocus(target, err)
	}
	if target.Action.Kind != "" && focus == "" {
		return "", control.ErrStaleObservation
	}
	if target.Action.Kind == "click" {
		if err := a.checkClick(ctx, *w, target, visible); err != nil {
			return "", err
		}
	} else {
		a.clickTarget = ""
	}
	return focus, nil
}

func (a *strictHost) checkClick(ctx context.Context, w v1.DesktopWindow, t desktop.Target, visible []v1.DesktopWindow) error {
	x, y := a.display.X+t.X, a.display.Y+t.Y
	if !containsPoint(w.Bounds, x, y) {
		return control.ErrStaleObservation
	}
	for _, above := range visible {
		if above.ID == w.ID {
			break
		}
		if containsPoint(above.Bounds, x, y) {
			return control.ErrStaleObservation
		}
	}
	hit, err := a.native.hitTarget(ctx, w, x, y)
	if err != nil {
		_, err = unavailableFocus(t, err)
		return err
	}
	if hit == "" || a.clickTarget != "" && a.clickTarget != hit {
		return control.ErrStaleObservation
	}
	// The frame has no click coordinates. Pin the first proven hit at action
	// admission and require the same control during the dispatch recheck.
	a.clickTarget = hit
	return nil
}

func containsPoint(r v1.DesktopRect, x, y int) bool {
	return x >= r.X && y >= r.Y && x < r.X+r.Width && y < r.Y+r.Height
}

// A clipped rectangle can describe an off-display editor. Require the whole
// control inside the observed window and display before allowing a mutation.
func strictControlBounds(bounds, window v1.DesktopRect, d v1.DesktopDisplay) bool {
	clip, ok := clipDesktopRectToDisplay(bounds, d)
	return ok && clip == bounds && containsPoint(window, bounds.X, bounds.Y) &&
		containsPoint(window, bounds.X+bounds.Width-1, bounds.Y+bounds.Height-1)
}

// An ambiguous focus can be observed but cannot serve as an input proof.
// Never swallow cancellation, locks, or a loss of the session's permissions.
func unavailableFocus(t desktop.Target, err error) (string, error) {
	err = strictError(err)
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded), errors.Is(err, desktop.ErrLocked), errors.Is(err, desktop.ErrEvidenceLost):
		return "", err
	case t.Action.Kind == "":
		return "", nil
	default:
		return "", errors.Join(control.ErrStaleObservation, err)
	}
}

func (a *strictHost) semantic(ctx context.Context, r strictReference, action v1.DesktopAction, dispatch desktop.Dispatch) error {
	engine, ok := a.host.a11y.(strictAccessibility)
	if !ok || a.bound.InputPolicy != v1.DesktopPolicyTargeted || action.Mode != "accessibility" ||
		action.WindowID != r.window.ID || action.Ref != r.target.Element.Ref || (action.Kind != "invoke" && action.Kind != "set_value") {
		return v1.ErrElementStale
	}
	return engine.strictElement(ctx, r.window, r.target, action, dispatch)
}

func (a *strictHost) Execute(ctx context.Context, action v1.DesktopStrictAction, dispatch desktop.Dispatch) (desktop.Receipt, error) {
	defer a.discardTree()
	if !slices.Contains(a.bound.Actions, action.Spec()) || dispatch == nil {
		return desktop.Receipt{}, v1.ErrCapabilityUnavailable
	}
	input := v1.DesktopAction{
		Kind: action.Kind, Mode: action.Mode, Ref: action.Ref, WindowID: action.WindowID,
		Key: action.Key, Button: action.Button, CoordSpace: action.CoordSpace,
	}
	if action.Text != nil {
		input.Text = *action.Text
	}
	if action.X != nil && action.Y != nil {
		input.X, input.Y = float64(*action.X), float64(*action.Y)
	}
	switch a.bound.InputPolicy {
	case v1.DesktopPolicyTargeted:
		return desktop.Receipt{}, strictError(a.semantic(ctx, a.elements[action.Ref], input, dispatch))
	case v1.DesktopPolicyShared:
		input.Mode = "input"
		return desktop.Receipt{}, strictError(a.sharedInput(ctx, input, dispatch))
	default:
		return desktop.Receipt{}, control.ErrControlDenied
	}
}

func (a *strictHost) sharedInput(ctx context.Context, input v1.DesktopAction, dispatch desktop.Dispatch) error {
	if !a.active.Load() || !a.native.overrideReady() {
		return ErrDesktopInputPermissionRequired
	}
	if err := validateHostAction(input); err != nil {
		return err
	}
	display := a.display
	send := func() error {
		return a.native.execute(ctx, input, display, display.Width, display.Height, dispatch)
	}
	switch input.Kind {
	case "click", "key":
		return send()
	case "type":
		if input.Text == "" || strings.IndexFunc(input.Text, unicode.IsControl) >= 0 {
			return errors.Join(v1.ErrCapabilityUnavailable, errors.New("shared text requires printable input, use a negotiated key for control characters"))
		}
		// One batch fits one Quartz Unicode event pair, even for surrogate
		// pairs. The same bound applies to the Windows SendInput array.
		for chunk := range slices.Chunk([]rune(input.Text), 8) {
			if err := ctx.Err(); err != nil {
				return err
			}
			input.Text = string(chunk)
			if err := send(); err != nil {
				return err
			}
		}
		return nil
	default:
		return v1.ErrCapabilityUnavailable
	}
}
