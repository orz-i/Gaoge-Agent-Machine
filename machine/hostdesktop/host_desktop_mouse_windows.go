//go:build windows

package hostdesktop

import (
	"errors"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func hostVirtualBounds() (int, int, int, int) {
	metric := func(index uintptr) int { return int(int32(hostCall(hostUser32, "GetSystemMetrics", index))) }
	return metric(76), metric(77), metric(78), metric(79)
}

func hostButtonFlags(button string) (uint32, uint32, error) {
	switch nonempty(button, "left") {
	case "left":
		return 2, 4, nil
	case "right":
		return 8, 16, nil
	case "middle":
		return 32, 64, nil
	default:
		return 0, 0, errors.New("unsupported desktop mouse button")
	}
}

func hostButtonEvent(x, y int32, flags, upFlag uint32, up bool) hostInputEvent {
	event := hostMouseEvent(x, y, flags|0xc001, 0) // MOVE | ABSOLUTE | VIRTUALDESK
	event.tracking, event.up, event.held = true, up, hostHeldInput{button: upFlag}
	return event
}

func (w *hostWindowsDriver) hostMouseAction(action v1.DesktopAction, display v1.DesktopDisplay, fw, fh int) error {
	vx, vy, vw, vh := hostVirtualBounds()
	x, y, _, _, err := mapDesktopPointToVirtualDesktop(action.X, action.Y, action.CoordSpace, fw, fh, display, vx, vy, vw, vh)
	if err != nil {
		return err
	}
	if action.Kind == "move" {
		return w.sendHostMouseInputs(action, []hostInputEvent{hostMouseEvent(x, y, 0xc001, 0)})
	}
	if action.Kind == "scroll" {
		return w.sendHostMouseInputs(action, hostScrollEvents(action, x, y))
	}
	if action.Kind == "right_click" {
		action.Button = "right"
	}
	down, up, err := hostButtonFlags(action.Button)
	if err != nil {
		return err
	}
	events := hostClickEvents(action, x, y, down, up)
	return w.sendHostMouseInputs(action, events)
}

func (w *hostWindowsDriver) sendHostMouseInputs(action v1.DesktopAction, events []hostInputEvent) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if isDesktopLocked() {
		return ErrDesktopLocked
	}
	modifiers, err := hostModifierKeys(action.Modifiers)
	if err != nil {
		return err
	}
	down, up := w.hostModifierEvents(modifiers)
	return w.sendHostInputsLocked(append(append(down, events...), up...))
}

func hostClickEvents(action v1.DesktopAction, x, y int32, down, up uint32) []hostInputEvent {
	if action.Kind == "down" {
		return []hostInputEvent{hostButtonEvent(x, y, down, up, false)}
	}
	if action.Kind == "up" {
		return []hostInputEvent{hostButtonEvent(x, y, up, up, true)}
	}
	count := clampHostInt(action.ClickCount, 1, 3)
	if action.Kind == "double_click" {
		count = 2
	}
	events := make([]hostInputEvent, 0, count*2)
	for range count {
		events = append(events, hostButtonEvent(x, y, down, up, false), hostButtonEvent(x, y, up, up, true))
	}
	return events
}

func hostScrollEvents(action v1.DesktopAction, x, y int32) []hostInputEvent {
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
	var events []hostInputEvent
	if dy != 0 {
		events = append(events, hostMouseEvent(x, y, 0xc801, uint32(int32(-clampHostInt(dy, -12000, 12000)))))
	}
	if dx != 0 {
		events = append(events, hostMouseEvent(x, y, 0xd001, uint32(int32(clampHostInt(dx, -12000, 12000)))))
	}
	return events
}
