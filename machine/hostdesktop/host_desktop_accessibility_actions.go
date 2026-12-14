package hostdesktop

import (
	"context"
	"errors"
	"strings"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func hostSemanticAction(kind string) bool {
	switch kind {
	case "invoke", "set_value", "toggle", "select", "expand", "collapse", "focus":
		return true
	default:
		return false
	}
}

func (d *HostDesktop) routeDesktopAction(ctx context.Context, action v1.DesktopAction, state v1.DesktopSnapshot, display v1.DesktopDisplay, dispatch func(func() error) error) (string, error) {
	var target *DesktopResolvedElement
	if action.Ref != "" {
		var err error
		target, err = d.resolveDesktopElement(action.Ref)
		if err != nil {
			return "", err
		}
	}
	switch action.Mode {
	case "accessibility":
		if target == nil {
			return "", ErrDesktopActionUnsupported
		}
		return d.dispatchDesktopElement(ctx, *target, action, dispatch)
	case "background":
		return d.dispatchDesktopBackground(ctx, target, action, state, display, dispatch)
	case "input":
		return d.dispatchDesktopInput(ctx, target, action, state, display, dispatch)
	default:
		return d.dispatchDesktopAuto(ctx, target, action, state, display, dispatch)
	}
}

func (d *HostDesktop) dispatchDesktopElement(ctx context.Context, target DesktopResolvedElement, action v1.DesktopAction, dispatch func(func() error) error) (string, error) {
	if fenced, ok := d.a11y.(hostDesktopFencedElementAction); ok {
		return "accessibility", fenced.performElementActionFenced(ctx, target, action, dispatch)
	}
	err := dispatch(func() error {
		_, err := d.a11y.performElementAction(ctx, target, action)
		return err
	})
	return "accessibility", err
}

func (d *HostDesktop) dispatchDesktopBackground(ctx context.Context, target *DesktopResolvedElement, action v1.DesktopAction, state v1.DesktopSnapshot, display v1.DesktopDisplay, dispatch func(func() error) error) (string, error) {
	err := dispatch(func() error {
		window := desktopActionWindow(state, action)
		// Window IDs are opaque to the shared layer. The OS driver resolves the
		// ID/title in action; an element's native window handle is already known.
		var handle uintptr
		if target != nil {
			handle = target.WindowHandle
		}
		if window != nil && action.WindowID == "" {
			action.WindowID = window.ID
		}
		return d.a11y.performBackgroundAction(ctx, handle, target, action, display, state.Width, state.Height)
	})
	return "background", err
}

func desktopActionWindow(state v1.DesktopSnapshot, action v1.DesktopAction) *v1.DesktopWindow {
	if action.WindowID == "" && action.WindowTitle == "" {
		return state.ActiveWindow
	}
	for _, window := range state.Windows {
		if action.WindowID != "" && window.ID == action.WindowID {
			return &window
		}
		if action.WindowID == "" && strings.Contains(strings.ToLower(window.Title+" "+window.ProcessName), strings.ToLower(action.WindowTitle)) {
			return &window
		}
	}
	return nil
}

func (d *HostDesktop) dispatchDesktopInput(ctx context.Context, target *DesktopResolvedElement, action v1.DesktopAction, state v1.DesktopSnapshot, display v1.DesktopDisplay, dispatch func(func() error) error) (string, error) {
	if hostSemanticAction(action.Kind) {
		return "", ErrDesktopActionUnsupported
	}
	if target != nil && hostPointerInput(action) {
		bounds := target.Element.Bounds
		if bounds.Width <= 0 || bounds.Height <= 0 {
			return "", ErrDesktopActionUnsupported
		}
		if validator, ok := d.a11y.(interface {
			validatePointerTarget(context.Context, DesktopResolvedElement) error
		}); ok {
			if err := validator.validatePointerTarget(ctx, *target); err != nil {
				return "input", err
			}
		}
		if action.Kind == "drag" {
			x, y, err := resolveDesktopPoint(action.EndX, action.EndY, action.CoordSpace, state.Width, state.Height, display)
			if err != nil {
				return "", err
			}
			action.EndX, action.EndY = float64(x), float64(y)
		}
		action.X, action.Y = float64(bounds.X+bounds.Width/2), float64(bounds.Y+bounds.Height/2)
		action.CoordSpace = "screen"
	}
	method := "input"
	if action.Kind == "focus_window" {
		method = "window"
	}
	return method, d.driver.execute(ctx, action, display, state.Width, state.Height, dispatch)
}

func (d *HostDesktop) dispatchDesktopAuto(ctx context.Context, target *DesktopResolvedElement, action v1.DesktopAction, state v1.DesktopSnapshot, display v1.DesktopDisplay, dispatch func(func() error) error) (string, error) {
	if target == nil {
		if hostSemanticAction(action.Kind) {
			return "", ErrDesktopActionUnsupported
		}
		return d.dispatchDesktopInput(ctx, nil, action, state, display, dispatch)
	}
	method, err := d.dispatchDesktopElement(ctx, *target, action, dispatch)
	if !errors.Is(err, ErrDesktopActionUnsupported) {
		return method, err
	}
	if hostSemanticAction(action.Kind) && action.Kind != "invoke" && action.Kind != "set_value" {
		return method, err
	}
	if target.NativeHandle == 0 && target.WindowHandle == 0 {
		return method, ErrDesktopActionUnsupported
	}
	return d.dispatchDesktopBackground(ctx, target, action, state, display, dispatch)
}
