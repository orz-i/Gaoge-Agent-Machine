//go:build darwin

package hostdesktop

import (
	"context"
	"errors"
	"sync"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// Keep planning and the ledger independent of Quartz object lifetimes.
type darwinInputEvent struct {
	kind   uint32 // CGEventType
	flags  uint64
	key    uint16
	text   []uint16
	button uint32
	point  darwinInputPoint
	clicks int
	dx, dy int32
}

type darwinInputOutput interface {
	prepare(context.Context) error
	ready(context.Context, bool) error
	checkDisplay(v1.DesktopDisplay) error
	modifiers() uint64
	post(context.Context, darwinInputEvent) error
	focus(context.Context, string, string, darwinInputBatches) error
	finish()
}

type darwinInput struct {
	mu             sync.Mutex
	override       darwinOverrideState
	output         darwinInputOutput
	keys           [128]bool // ANSI A is key 0. Keep it distinct from left mouse button 0.
	buttons        [3]bool
	point          darwinInputPoint
	pendingRelease bool
}

// Each call crosses the shared owner, epoch, geometry and cancellation fence.
// Long gestures and text release the fence between bounded batches.
type darwinInputBatches func(func() error) error

func (i *darwinInput) execute(ctx context.Context, action v1.DesktopAction, display v1.DesktopDisplay, fw, fh int, dispatch func(func() error) error) (err error) {
	defer func() {
		if err != nil {
			err = errors.Join(err, i.release())
		}
	}()
	if action.Kind == "focus_window" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
	}
	if err := i.prepare(ctx); err != nil {
		return err
	}
	batch := func(send func() error) error {
		return dispatch(func() error { return i.batch(ctx, send) })
	}
	if hostPointerInput(action) {
		pointer := i.pointerBatches(display, batch)
		if action.Kind == "drag" {
			return i.drag(ctx, action, display, fw, fh, pointer)
		}
		return pointer(func() error { return i.mouseAction(ctx, action, display, fw, fh) })
	}
	switch action.Kind {
	case "focus_window":
		return i.output.focus(ctx, action.WindowID, action.WindowTitle, batch)
	case "type", "char", "paste":
		return i.typeText(ctx, action.Text, batch)
	case "key", "press", "hotkey", "down", "up":
		return batch(func() error { return i.keyboardAction(ctx, action) })
	default:
		return errors.New("unsupported desktop input")
	}
}

// Hotplug or rotation can precede the next periodic topology update. Check
// each pointer batch, including every step of a drag, before any key or mouse down.
func (i *darwinInput) pointerBatches(display v1.DesktopDisplay, batch darwinInputBatches) darwinInputBatches {
	return func(send func() error) error {
		return batch(func() error {
			if err := i.output.checkDisplay(display); err != nil {
				return err
			}
			return send()
		})
	}
}

// The action gate serializes output initialization. Wait for the listener
// outside both locks so takeover and release can proceed during startup.
func (i *darwinInput) prepare(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if i.output == nil {
		api, err := darwinInputBindings()
		if err != nil {
			return err
		}
		i.output = &darwinQuartzInput{darwinInputAPI: api, override: &i.override}
	}
	return i.output.prepare(ctx)
}

func (i *darwinInput) batch(ctx context.Context, send func() error) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	// If a release was denied while locked, retry it before accepting input
	// from the next owner. Recheck full authorization after those events.
	if i.pendingRelease {
		if err := i.cleanupLocked(); err != nil {
			return err
		}
	}
	if err := i.output.ready(ctx, false); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	err := send()
	if !i.holding() {
		i.output.finish()
	}
	if err != nil {
		return err
	}
	return ctx.Err()
}

func (i *darwinInput) holding() bool {
	return i.buttons != [3]bool{} || i.keys != [128]bool{}
}

func (i *darwinInput) post(ctx context.Context, e darwinInputEvent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	switch e.kind {
	case darwinLeftDragged, darwinRightDragged, darwinOtherDragged:
		// Some views track a drag using NSEvent deltas instead of location.
		e.dx, e.dy = int32(e.point.X-i.point.X), int32(e.point.Y-i.point.Y)
	}
	if err := i.output.post(ctx, e); err != nil {
		return err
	}
	// CGEventPost is void. Record each successfully created and posted event
	// immediately so a later allocation failure can unwind a partial chord.
	if e.kind == darwinKeyDown || e.kind == darwinKeyUp {
		i.keys[e.key] = e.kind == darwinKeyDown
		return nil
	}
	if e.kind == darwinScroll {
		return nil
	}
	i.point = e.point
	switch e.kind {
	case darwinLeftDown, darwinRightDown, darwinOtherDown:
		i.buttons[e.button] = true
	case darwinLeftUp, darwinRightUp, darwinOtherUp:
		i.buttons[e.button] = false
	}
	return nil
}

func (i *darwinInput) release() error {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.cleanupLocked()
}

// A manual hold belongs to the previous display. Capture can also notice a
// brief lock before the listener does. Keep denied ups pending until unlock.
func (i *darwinInput) displayInvalidated() {
	i.release() //nolint:errcheck // retryRelease and the next input batch retry all failed ups.
}

func (i *darwinInput) retryRelease() {
	// The listener must stay responsive if a native input call is in flight.
	if !i.mu.TryLock() {
		return
	}
	defer i.mu.Unlock()
	if i.pendingRelease {
		i.cleanupLocked() //nolint:errcheck // Still-pending releases block the next batch and are retried at Close.
	}
}

func (i *darwinInput) cleanupLocked() error {
	if !i.holding() {
		return nil
	}
	defer i.output.finish()
	if err := i.output.ready(context.Background(), true); err != nil {
		i.pendingRelease = true
		return err
	}
	return i.releaseLocked()
}

func (i *darwinInput) releaseLocked() error {
	// Cancellation and ownership transfer must always be able to send ups.
	// Try every tracked input, including when an earlier release failed.
	ctx := context.Background()
	var err error
	for key, down := range i.keys {
		if down && darwinKeyModifier(uint16(key)) == 0 {
			err = errors.Join(err, i.postKey(ctx, uint16(key), false))
		}
	}
	for button, down := range i.buttons {
		if down {
			err = errors.Join(err, i.postButton(ctx, uint32(button), false, i.point, 1))
		}
	}
	for _, key := range darwinModifierKeys {
		if i.keys[key] {
			err = errors.Join(err, i.postKey(ctx, key, false))
		}
	}
	i.pendingRelease = i.holding()
	return err
}
