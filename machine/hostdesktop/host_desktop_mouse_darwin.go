//go:build darwin

package hostdesktop

import (
	"context"
	"errors"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

const (
	darwinLeftDown     = 1
	darwinLeftUp       = 2
	darwinRightDown    = 3
	darwinRightUp      = 4
	darwinMouseMoved   = 5
	darwinLeftDragged  = 6
	darwinRightDragged = 7
	darwinScroll       = 22
	darwinOtherDown    = 25
	darwinOtherUp      = 26
	darwinOtherDragged = 27
)

// Indexed by CGMouseButton, which starts at zero for the primary button.
var darwinMouseKinds = [...]struct{ down, up, drag uint32 }{
	{darwinLeftDown, darwinLeftUp, darwinLeftDragged},
	{darwinRightDown, darwinRightUp, darwinRightDragged},
	{darwinOtherDown, darwinOtherUp, darwinOtherDragged},
}

func darwinMouseButton(name string) (uint32, error) {
	switch nonempty(name, "left") {
	case "left":
		return 0, nil
	case "right":
		return 1, nil
	case "middle":
		return 2, nil
	default:
		return 0, errors.New("unsupported desktop mouse button")
	}
}

func (i *darwinInput) postButton(ctx context.Context, button uint32, down bool, point darwinInputPoint, clicks int) error {
	kind := darwinMouseKinds[button].up
	if down {
		kind = darwinMouseKinds[button].down
	}
	return i.post(ctx, darwinInputEvent{kind: kind, point: point, button: button, flags: i.heldFlags(), clicks: clicks})
}

func (i *darwinInput) move(ctx context.Context, point darwinInputPoint) error {
	e := darwinInputEvent{kind: darwinMouseMoved, point: point, flags: i.heldFlags()}
	for button, held := range i.buttons {
		if held {
			e.button, e.kind = uint32(button), darwinMouseKinds[button].drag
			break
		}
	}
	return i.post(ctx, e)
}

func (i *darwinInput) mouseAction(ctx context.Context, a v1.DesktopAction, display v1.DesktopDisplay, fw, fh int) error {
	x, y, err := resolveDesktopPoint(a.X, a.Y, a.CoordSpace, fw, fh, display)
	if err != nil {
		return err
	}
	if a.Kind == "right_click" {
		a.Button = "right"
	}
	button, err := darwinMouseButton(a.Button)
	if err != nil {
		return err
	}
	keys, err := darwinActionKeys(a.Modifiers, nil)
	if err != nil {
		return err
	}
	added, err := i.pressKeys(ctx, keys)
	if err != nil {
		return err
	}
	if err := i.pointer(ctx, a, button, darwinInputPoint{float64(x), float64(y)}); err != nil {
		return err
	}
	return i.releaseKeys(ctx, added)
}

func (i *darwinInput) pointer(ctx context.Context, a v1.DesktopAction, button uint32, point darwinInputPoint) error {
	switch a.Kind {
	case "move":
		return i.move(ctx, point)
	case "scroll":
		dx, dy := desktopScrollDeltas(a)
		if dx == 0 && dy == 0 {
			return nil
		}
		// The API uses positive right/down. Quartz axis 1 is positive up
		// and axis 2 positive left. Keep sub-detent trackpad deltas in pixels.
		return i.post(ctx, darwinInputEvent{
			kind: darwinScroll, point: point, flags: i.heldFlags(),
			dx: -int32(clampHostInt(dx, -12000, 12000)), dy: -int32(clampHostInt(dy, -12000, 12000)),
		})
	case "down", "up":
		down := a.Kind == "down"
		if down == i.buttons[button] {
			return nil
		}
		return i.postButton(ctx, button, down, point, clampHostInt(a.ClickCount, 1, 3))
	}
	if i.buttons[button] {
		return errors.New("desktop mouse button already held")
	}
	count := clampHostInt(a.ClickCount, 1, 3)
	if a.Kind == "double_click" {
		count = 2
	}
	for n := 1; n <= count; n++ {
		if err := i.postButton(ctx, button, true, point, n); err != nil {
			return err
		}
		if err := i.postButton(ctx, button, false, point, n); err != nil {
			return err
		}
	}
	return nil
}

func (i *darwinInput) drag(ctx context.Context, a v1.DesktopAction, display v1.DesktopDisplay, fw, fh int, batch darwinInputBatches) error {
	x, y, err := resolveDesktopPoint(a.X, a.Y, a.CoordSpace, fw, fh, display)
	if err != nil {
		return err
	}
	ex, ey, err := resolveDesktopPoint(a.EndX, a.EndY, a.CoordSpace, fw, fh, display)
	if err != nil {
		return err
	}
	button, err := darwinMouseButton(a.Button)
	if err != nil {
		return err
	}
	keys, err := darwinActionKeys(a.Modifiers, nil)
	if err != nil {
		return err
	}
	var added []uint16
	if err := batch(func() error {
		if i.buttons[button] {
			return errors.New("desktop mouse button already held")
		}
		added, err = i.pressKeys(ctx, keys)
		if err != nil {
			return err
		}
		return i.postButton(ctx, button, true, darwinInputPoint{float64(x), float64(y)}, 1)
	}); err != nil {
		return err
	}
	for step := 1; step <= 12; step++ {
		if err := waitHostDesktop(ctx, 12); err != nil {
			return err
		}
		px, py := hostInterpolateDragPoint(x, y, ex, ey, step, 12)
		if err := batch(func() error {
			if !i.buttons[button] { // A manual viewer disconnected mid-drag.
				return context.Canceled
			}
			return i.post(ctx, darwinInputEvent{
				kind: darwinMouseKinds[button].drag, button: button,
				flags: i.heldFlags(), point: darwinInputPoint{float64(px), float64(py)},
			})
		}); err != nil {
			return err
		}
	}
	return batch(func() error {
		if !i.buttons[button] {
			return context.Canceled
		}
		if err := i.postButton(ctx, button, false, i.point, 1); err != nil {
			return err
		}
		return i.releaseKeys(ctx, added)
	})
}
