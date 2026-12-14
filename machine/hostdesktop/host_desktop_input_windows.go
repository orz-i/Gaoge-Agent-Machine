//go:build windows

package hostdesktop

import (
	"context"
	"errors"
	"sort"
	"time"
	"unsafe"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// INPUT's union is 32 bytes on both Windows targets. uintptr gives the union
// its required eight-byte alignment on amd64 and arm64 (sizeof(INPUT) = 40).
type hostWinInput struct {
	kind uint32
	data [4]uintptr
}

type hostMouseInput struct {
	x, y  int32
	data  uint32
	flags uint32
	time  uint32
	extra uintptr
}

type hostKeyInput struct {
	vk, scan uint16
	flags    uint32
	time     uint32
	extra    uintptr
}

type hostHeldInput struct {
	key, scan uint16
	button    uint32
	unicode   bool
	extended  bool
}

type hostInputEvent struct {
	input    hostWinInput
	held     hostHeldInput
	tracking bool
	up       bool
}

func hostMouseEvent(x, y int32, flags, data uint32) hostInputEvent {
	event := hostInputEvent{}
	*(*hostMouseInput)(unsafe.Pointer(&event.input.data[0])) = hostMouseInput{x: x, y: y, flags: flags, data: data}
	return event
}

func hostKeyEvent(vk, scan uint16, flags uint32) hostInputEvent {
	event := hostInputEvent{input: hostWinInput{kind: 1}, tracking: true, up: flags&2 != 0}
	*(*hostKeyInput)(unsafe.Pointer(&event.input.data[0])) = hostKeyInput{vk: vk, scan: scan, flags: flags}
	event.held = hostHeldInput{key: vk, scan: scan, unicode: flags&4 != 0, extended: flags&1 != 0}
	return event
}

func (w *hostWindowsDriver) sendHostInputs(events []hostInputEvent) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if isDesktopLocked() {
		return ErrDesktopLocked
	}
	return w.sendHostInputsLocked(events)
}

func (w *hostWindowsDriver) sendHostInputsLocked(events []hostInputEvent) error {
	if len(events) == 0 {
		return nil
	}
	// The release path contains only tracked ups and must remain available
	// during takeover. A partial send may have left a key or button down.
	if w.strictShared && !events[0].up {
		if err := w.checkActivityLocked(); err != nil {
			return err
		}
	}
	inputs := make([]hostWinInput, len(events))
	tick := uint32(hostCall(hostKernel32, "GetTickCount"))
	for i := range events {
		inputs[i] = events[i].input
		if inputs[i].kind == 1 {
			(*hostKeyInput)(unsafe.Pointer(&inputs[i].data[0])).time = tick
		} else {
			(*hostMouseInput)(unsafe.Pointer(&inputs[i].data[0])).time = tick
		}
	}
	accepted := int(hostCall(hostUser32, "SendInput", uintptr(len(inputs)), uintptr(unsafe.Pointer(&inputs[0])), unsafe.Sizeof(inputs[0])))
	for _, event := range events[:min(accepted, len(events))] {
		w.recordHostInput(event)
	}
	if accepted > 0 {
		w.injectedAt, w.injectedTick = time.Now(), tick
		hostCall(hostUser32, "GetCursorPos", uintptr(unsafe.Pointer(&w.injectedPos)))
	}
	if accepted != len(events) {
		return ErrDesktopInputBlocked
	}
	return nil
}

func (w *hostWindowsDriver) recordHostInput(event hostInputEvent) {
	if !event.tracking {
		return
	}
	if event.up {
		delete(w.held, event.held)
	} else {
		w.held[event.held] = struct{}{}
	}
}

func (w *hostWindowsDriver) release() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.strictShared && len(w.held) != 0 {
		if isDesktopLocked() {
			return ErrDesktopLocked
		}
		if _, err := windowsLogin(); err != nil {
			return err
		}
	}
	events := make([]hostInputEvent, 0, len(w.held))
	for held := range w.held {
		events = append(events, hostReleaseEvent(held))
	}
	// Stable releases put ordinary keys before modifiers, then mouse buttons.
	sort.Slice(events, func(i, j int) bool { return events[i].held.key > events[j].held.key })
	// sendHostInputsLocked removes only accepted ups. Preserve unconfirmed
	// releases for Stop and Close after a partial SendInput.
	return w.sendHostInputsLocked(events)
}

func hostReleaseEvent(held hostHeldInput) hostInputEvent {
	if held.button != 0 {
		event := hostMouseEvent(0, 0, held.button, 0)
		event.held, event.tracking, event.up = held, true, true
		return event
	}
	flags := uint32(2)
	if held.unicode {
		flags |= 4
	}
	if held.extended {
		flags |= 1
	}
	return hostKeyEvent(held.key, held.scan, flags)
}

func (w *hostWindowsDriver) execute(ctx context.Context, action v1.DesktopAction, display v1.DesktopDisplay, fw, fh int, dispatch func(func() error) error) (err error) {
	defer func() {
		if err != nil {
			err = errors.Join(err, w.release())
		}
	}()
	switch action.Kind {
	case "focus_window":
		return dispatch(func() error { return FocusWindow(action.WindowID, action.WindowTitle) })
	case "drag":
		return w.hostDrag(ctx, action, display, fw, fh, dispatch)
	case "click", "double_click", "right_click", "move", "scroll":
		return dispatch(func() error { return w.hostMouseAction(action, display, fw, fh) })
	case "down", "up":
		if action.Button != "" {
			return dispatch(func() error { return w.hostMouseAction(action, display, fw, fh) })
		}
		fallthrough
	case "type", "char", "paste", "key", "press", "hotkey":
		return dispatch(func() error { return w.hostKeyboardAction(action) })
	default:
		return errors.New("unsupported desktop input")
	}
}

func (w *hostWindowsDriver) hostDrag(ctx context.Context, action v1.DesktopAction, display v1.DesktopDisplay, fw, fh int, dispatch func(func() error) error) error {
	startX, startY, err := resolveDesktopPoint(action.X, action.Y, action.CoordSpace, fw, fh, display)
	if err != nil {
		return err
	}
	endX, endY, err := resolveDesktopPoint(action.EndX, action.EndY, action.CoordSpace, fw, fh, display)
	if err != nil {
		return err
	}
	start := action
	start.Kind, start.Button = "down", nonempty(action.Button, "left")
	start.CoordSpace, start.X, start.Y = "screen", float64(startX), float64(startY)
	if err := dispatch(func() error { return w.hostMouseAction(start, display, fw, fh) }); err != nil {
		return err
	}
	defer func() {
		w.release() //nolint:errcheck // Always attempt release after drag failure; the original dispatch error is preserved.
	}()
	for step := 1; step <= 12; step++ {
		if err := waitHostDesktop(ctx, 12); err != nil {
			return err
		}
		px, py := hostInterpolateDragPoint(startX, startY, endX, endY, step, 12)
		move := v1.DesktopAction{Kind: "move", CoordSpace: "screen", X: float64(px), Y: float64(py)}
		if err := dispatch(func() error { return w.hostMouseAction(move, display, fw, fh) }); err != nil {
			return err
		}
	}
	start.Kind, start.X, start.Y = "up", float64(endX), float64(endY)
	return dispatch(func() error { return w.hostMouseAction(start, display, fw, fh) })
}
