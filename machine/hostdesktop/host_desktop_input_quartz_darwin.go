//go:build darwin

package hostdesktop

import (
	"context"
	"errors"
	"os"
	"sync"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// CGPoint consists of two CGFloats passed by value on both Darwin ABIs.
type darwinInputPoint struct{ X, Y float64 }

const (
	darwinSessionTap = 1  // kCGSessionEventTap
	darwinHIDState   = 1  // kCGEventSourceStateHIDSystemState
	darwinPrivate    = -1 // kCGEventSourceStatePrivate

	darwinClickState = 1                  // kCGMouseEventClickState
	darwinKeyField   = 9                  // kCGKeyboardEventKeycode
	darwinSourceData = 42                 // kCGEventSourceUserData
	darwinInputTag   = 0x47414d5f494e5054 // GAM_INPT
)

type darwinInputCG struct {
	CGPreflightListenEventAccess                            func() bool
	CGPreflightPostEventAccess                              func() bool
	CGEventSourceCreate                                     func(int32) uintptr
	CGEventSourceSetUserData                                func(uintptr, int64)
	CGEventSourceSetLocalEventsSuppressionInterval          func(uintptr, float64)
	CGEventSourceSetLocalEventsFilterDuringSuppressionState func(uintptr, uint32, uint32)
	CGEventSourceFlagsState                                 func(int32) uint64
	CGEventSourceButtonState                                func(int32, uint32) bool
	CGEventCreateKeyboardEvent                              func(uintptr, uint16, bool) uintptr
	CGEventKeyboardSetUnicodeString                         func(uintptr, uintptr, *uint16)
	CGEventCreateMouseEvent                                 func(uintptr, uint32, darwinInputPoint, uint32) uintptr
	// The original CGEventCreateScrollWheelEvent is variadic. Use the fixed
	// signature to pass both axes in the correct registers on Apple Silicon.
	CGEventCreateScrollWheelEvent2 func(uintptr, uint32, uint32, int32, int32, int32) uintptr
	CGEventSetLocation             func(uintptr, darwinInputPoint)
	CGEventSetFlags                func(uintptr, uint64)
	CGEventSetIntegerValueField    func(uintptr, uint32, int64)
	CGEventPost                    func(uint32, uintptr)
	CGEventGetIntegerValueField    func(uintptr, uint32) int64
	CGEventGetFlags                func(uintptr) uint64
	CGEventTapCreate               func(uint32, uint32, uint32, uint64, uintptr, uintptr) uintptr
	CGEventTapEnable               func(uintptr, bool)
	CGEventTapIsEnabled            func(uintptr) bool
}

type darwinInputCF struct {
	CFRelease                     func(uintptr)
	CFStringCreateWithCString     func(uintptr, string, uint32) uintptr
	CFMachPortCreateRunLoopSource func(uintptr, uintptr, int) uintptr
	CFMachPortInvalidate          func(uintptr)
	CFRunLoopGetCurrent           func() uintptr
	CFRunLoopAddSource            func(uintptr, uintptr, uintptr)
	CFRunLoopRemoveSource         func(uintptr, uintptr, uintptr)
	CFRunLoopRunInMode            func(uintptr, float64, bool) int32
}

type darwinInputAPI struct {
	darwinInputCG
	darwinInputCF
	desktop *darwinAPI
}

var darwinInputBindings = sync.OnceValues(func() (*darwinInputAPI, error) {
	desktop, err := darwinNative()
	if err != nil {
		return nil, err
	}
	api := &darwinInputAPI{desktop: desktop}
	if err := bindDarwinFunctions("CoreGraphics", &api.darwinInputCG); err != nil {
		return nil, err
	}
	if err := bindDarwinFunctions("CoreFoundation", &api.darwinInputCF); err != nil {
		return nil, err
	}
	return api, nil
})

// Availability checks never request permission, create a tap, or send input.
func darwinInputReady() error {
	api, err := darwinInputBindings()
	if err != nil {
		return err
	}
	return api.inputPermission()
}

func (api *darwinInputAPI) inputPermission() error {
	if !api.CGPreflightPostEventAccess() || !api.CGPreflightListenEventAccess() {
		return ErrDesktopInputPermissionRequired
	}
	return nil
}

// A private event source keeps our synthetic key state separate from HID state.
// A source is shared across batches while a button or key remains down.
type darwinQuartzInput struct {
	*darwinInputAPI
	override *darwinOverrideState
	source   uintptr
}

func (api *darwinInputAPI) authorized() error {
	if err := api.desktop.permissions(os.Geteuid(), true); err != nil {
		return err
	}
	return api.inputPermission()
}

func (q *darwinQuartzInput) prepare(ctx context.Context) error {
	if err := q.authorized(); err != nil {
		return err
	}
	return q.override.wait(ctx)
}

func (q *darwinQuartzInput) ready(ctx context.Context, releasing bool) error {
	if releasing {
		// Only tracked ups may bypass capture, AX and listener checks. Never
		// post them to a locked screen or a different console user.
		if err := q.desktop.consoleReady(os.Geteuid()); err != nil {
			return err
		}
		if !q.CGPreflightPostEventAccess() {
			return ErrDesktopInputPermissionRequired
		}
		return nil
	}
	if err := q.authorized(); err != nil {
		return err
	}
	if !q.override.active.Load() {
		return ErrDesktopInputPermissionRequired
	}
	return ctx.Err()
}

func (q *darwinQuartzInput) modifiers() uint64 {
	return q.CGEventSourceFlagsState(darwinHIDState) & darwinModifiers
}

func (q *darwinQuartzInput) checkDisplay(display v1.DesktopDisplay) error {
	_, err := q.desktop.captureDisplay(display)
	return err
}

func (q *darwinQuartzInput) focus(ctx context.Context, id, title string, batch darwinInputBatches) error {
	return q.desktop.focusWindow(ctx, id, title, batch)
}

func (q *darwinQuartzInput) finish() {
	if q.source != 0 {
		q.CFRelease(q.source)
		q.source = 0
	}
}

func (q *darwinQuartzInput) post(ctx context.Context, e darwinInputEvent) error {
	if q.source == 0 {
		q.source = q.CGEventSourceCreate(darwinPrivate)
		if q.source == 0 {
			return errors.New("macOS desktop: create Quartz input source")
		}
		q.CGEventSourceSetUserData(q.source, darwinInputTag)
		// Local input must reach the session even during a synthetic drag.
		q.CGEventSourceSetLocalEventsSuppressionInterval(q.source, 0)
		const permitAll = 7
		q.CGEventSourceSetLocalEventsFilterDuringSuppressionState(q.source, permitAll, 0)
		q.CGEventSourceSetLocalEventsFilterDuringSuppressionState(q.source, permitAll, 1)
	}
	event := q.makeEvent(e)
	if event == 0 {
		return errors.New("macOS desktop: create Quartz input event")
	}
	defer q.CFRelease(event)
	if err := ctx.Err(); err != nil {
		return err
	}
	q.CGEventPost(darwinSessionTap, event)
	return nil
}

func (q *darwinQuartzInput) makeEvent(e darwinInputEvent) uintptr {
	var event uintptr
	switch e.kind {
	case darwinKeyDown, darwinKeyUp:
		event = q.CGEventCreateKeyboardEvent(q.source, e.key, e.kind == darwinKeyDown)
	case darwinScroll:
		const pixels = 0
		event = q.CGEventCreateScrollWheelEvent2(q.source, pixels, 2, e.dy, e.dx, 0)
	default:
		event = q.CGEventCreateMouseEvent(q.source, e.kind, e.point, e.button)
	}
	if event == 0 {
		return 0
	}
	q.CGEventSetFlags(event, e.flags)
	if len(e.text) > 0 {
		q.CGEventKeyboardSetUnicodeString(event, uintptr(len(e.text)), &e.text[0])
	}
	if e.kind == darwinScroll {
		q.CGEventSetLocation(event, e.point)
	} else if e.dx != 0 || e.dy != 0 {
		q.CGEventSetIntegerValueField(event, 4, int64(e.dx)) // kCGMouseEventDeltaX
		q.CGEventSetIntegerValueField(event, 5, int64(e.dy)) // kCGMouseEventDeltaY
	}
	if e.clicks != 0 {
		q.CGEventSetIntegerValueField(event, darwinClickState, int64(e.clicks))
	}
	return event
}
