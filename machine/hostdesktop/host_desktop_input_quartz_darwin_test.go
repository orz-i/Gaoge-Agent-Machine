//go:build darwin

package hostdesktop

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"unicode/utf16"
	"unsafe"

	"github.com/ebitengine/purego"
)

// Round-trip only locally created events. The copied table replaces the
// system post function before entering the production event builder.
func TestDarwinInputQuartzABI(t *testing.T) {
	if unsafe.Sizeof(darwinInputPoint{}) != 16 || unsafe.Alignof(darwinInputPoint{}) != 8 {
		t.Fatal("invalid CGPoint ABI")
	}
	native, err := darwinInputBindings()
	if err != nil {
		t.Fatal(err)
	}
	api := *native
	var inspect struct {
		CGEventGetType                  func(uintptr) uint32
		CGEventGetLocation              func(uintptr) darwinInputPoint
		CGEventKeyboardGetUnicodeString func(uintptr, uintptr, *uintptr, *uint16)
	}
	if err := bindDarwinFunctions("CoreGraphics", &inspect); err != nil {
		t.Fatal(err)
	}
	point := darwinInputPoint{-555.5, 230.25}
	var events int
	api.CGEventPost = func(location uint32, event uintptr) {
		events++
		if location != darwinSessionTap || api.CGEventGetIntegerValueField(event, darwinSourceData) != darwinInputTag {
			t.Fatal("unmarked or misrouted synthetic event")
		}
		switch inspect.CGEventGetType(event) {
		case darwinOtherDown:
			if inspect.CGEventGetLocation(event) != point || api.CGEventGetIntegerValueField(event, 3) != 2 || api.CGEventGetIntegerValueField(event, 1) != 3 || api.CGEventGetFlags(event) != darwinShiftFlag {
				t.Fatal("invalid mouse point/button/click count/flags")
			}
		case darwinScroll:
			if inspect.CGEventGetLocation(event) != point || api.CGEventGetIntegerValueField(event, 96) != -45 || api.CGEventGetIntegerValueField(event, 97) != 17 {
				t.Fatalf("scroll: %+v, axis1=%d axis2=%d", inspect.CGEventGetLocation(event), api.CGEventGetIntegerValueField(event, 96), api.CGEventGetIntegerValueField(event, 97))
			}
		case darwinKeyDown, darwinKeyUp:
			var units [32]uint16
			var n uintptr
			inspect.CGEventKeyboardGetUnicodeString(event, uintptr(len(units)), &n, &units[0])
			if n != 16 || string(utf16.Decode(units[:n])) != "你好😀123456789012" {
				t.Fatalf("invalid Unicode event, %d units: %x", n, units)
			}
		default:
			t.Fatalf("unexpected event type %d", inspect.CGEventGetType(event))
		}
	}
	q := &darwinQuartzInput{darwinInputAPI: &api}
	defer q.finish()
	units := utf16.Encode([]rune("你好😀123456789012"))
	for _, e := range []darwinInputEvent{
		{kind: darwinOtherDown, point: point, button: 2, clicks: 3, flags: darwinShiftFlag},
		{kind: darwinScroll, point: point, dx: 17, dy: -45},
		{kind: darwinKeyDown, text: units},
		{kind: darwinKeyUp, text: units},
	} {
		if err := q.post(t.Context(), e); err != nil {
			t.Fatal(err)
		}
	}
	if events != 4 {
		t.Fatalf("built %d events", events)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	setFlags := api.CGEventSetFlags
	api.CGEventSetFlags = func(event uintptr, flags uint64) {
		setFlags(event, flags)
		cancel()
	}
	if err := q.post(ctx, darwinInputEvent{kind: darwinKeyDown, text: units}); !errors.Is(err, context.Canceled) || events != 4 {
		t.Fatalf("cancellation during event construction: %v, posts %d", err, events)
	}
}

func TestDarwinInputPermissionAndOverrideStart(t *testing.T) {
	var post, listen bool
	var api darwinInputAPI
	api.CGPreflightPostEventAccess = func() bool { return post }
	api.CGPreflightListenEventAccess = func() bool { return listen }
	for _, post = range []bool{false, true} {
		for _, listen = range []bool{false, true} {
			err := api.inputPermission()
			if (post && listen && err != nil) || ((!post || !listen) && !errors.Is(err, ErrDesktopInputPermissionRequired)) {
				t.Fatalf("post=%v listen=%v: %v", post, listen, err)
			}
		}
	}
	var s darwinOverrideState
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("waiting for monitor ignored cancellation: %v", err)
	}
	close(s.startup())
	if err := s.wait(t.Context()); !errors.Is(err, ErrDesktopInputPermissionRequired) {
		t.Fatalf("disabled monitor permitted input: %v", err)
	}
}

// Local CF values stand in for WindowServer's dictionaries. No session,
// window or authorization information is read from the host.
func darwinTestSession(t *testing.T, a *darwinAPI) map[uintptr]uintptr {
	t.Helper()
	var cf struct {
		CFNumberCreate func(uintptr, int, *int32) uintptr
	}
	var cg struct {
		CGRectCreateDictionaryRepresentation func(darwinRect) uintptr
	}
	if err := bindDarwinFunctions("CoreFoundation", &cf); err != nil {
		t.Fatal(err)
	}
	if err := bindDarwinFunctions("CoreGraphics", &cg); err != nil {
		t.Fatal(err)
	}
	number := func(n int32) uintptr {
		ref := cf.CFNumberCreate(0, 3, &n)
		t.Cleanup(func() { a.CFRelease(ref) })
		return ref
	}
	dict := cg.CGRectCreateDictionaryRepresentation(darwinRect{-300, 75, 120, 30})
	t.Cleanup(func() { a.CFRelease(dict) })
	values := map[uintptr]uintptr{
		a.keys["kCGSSessionOnConsoleKey"]:  a.booleanTrue,
		a.keys["kCGSessionLoginDoneKey"]:   a.booleanTrue,
		a.keys["kCGSSessionUserIDKey"]:     number(int32(os.Geteuid())),
		a.keys["CGSSessionScreenIsLocked"]: a.booleanFalse,
		a.keys["kCGWindowBounds"]:          dict,
		a.keys["kCGWindowNumber"]:          number(9),
		a.keys["kCGWindowOwnerPID"]:        number(500),
		a.keys["kCGWindowIsOnscreen"]:      a.booleanTrue,
		a.keys["kCGWindowAlpha"]:           number(1),
		a.keys["kCGWindowLayer"]:           number(0),
	}
	a.CGSessionCopyCurrentDictionary = func() uintptr { return a.CFRetain(dict) }
	a.CFDictionaryGetValue = func(_ uintptr, key uintptr) uintptr { return values[key] }
	a.CGWindowListCopyWindowInfo = func(uint32, uint32) uintptr { return a.CFArrayCreate(0, &dict, 1, 0) }
	a.CGPreflightScreenCaptureAccess = func() bool { return true }
	a.AXIsProcessTrusted = func() bool { return true }
	return values
}

func TestDarwinInputReleasePermissionChecks(t *testing.T) {
	a := testDarwinAPI(t)
	values := darwinTestSession(t, a)
	// These permissions are deliberately unavailable: cleanup must not depend
	// on either Screen Recording or Accessibility TCC.
	a.CGPreflightScreenCaptureAccess = func() bool { t.Fatal("capture preflight during release"); return false }
	a.AXIsProcessTrusted = func() bool { t.Fatal("AX preflight during release"); return false }

	q := &darwinQuartzInput{darwinInputAPI: &darwinInputAPI{desktop: a}}
	q.CGPreflightPostEventAccess = func() bool { return true }
	q.CGPreflightListenEventAccess = func() bool { t.Fatal("listen preflight during release"); return false }
	var posted []uintptr
	q.CGEventSourceCreate = func(int32) uintptr { return 1 }
	q.CGEventSourceSetUserData = func(uintptr, int64) {}
	q.CGEventSourceSetLocalEventsSuppressionInterval = func(uintptr, float64) {}
	q.CGEventSourceSetLocalEventsFilterDuringSuppressionState = func(uintptr, uint32, uint32) {}
	q.CGEventCreateKeyboardEvent = func(_ uintptr, key uint16, down bool) uintptr {
		if down || key != darwinCommand {
			t.Fatal("cleanup did not send the tracked modifier up")
		}
		return darwinKeyUp
	}
	q.CGEventCreateMouseEvent = func(_ uintptr, kind uint32, _ darwinInputPoint, _ uint32) uintptr { return uintptr(kind) }
	q.CGEventSetFlags = func(uintptr, uint64) {}
	q.CGEventSetIntegerValueField = func(uintptr, uint32, int64) {}
	q.CGEventPost = func(tap uint32, event uintptr) {
		if tap != darwinSessionTap {
			t.Fatal("release posted to the wrong event stream")
		}
		posted = append(posted, event)
	}
	q.CFRelease = func(uintptr) {}
	i := darwinInput{output: q}
	i.keys[darwinCommand], i.buttons[0] = true, true
	values[a.keys["CGSSessionScreenIsLocked"]] = a.booleanTrue
	if err := i.release(); !errors.Is(err, ErrDesktopLocked) || !i.pendingRelease || len(posted) != 0 {
		t.Fatalf("locked session release: %v, posted %v", err, posted)
	}
	values[a.keys["CGSSessionScreenIsLocked"]] = a.booleanFalse
	q.CGPreflightPostEventAccess = func() bool { return false }
	if err := i.release(); !errors.Is(err, ErrDesktopInputPermissionRequired) || !i.pendingRelease || len(posted) != 0 {
		t.Fatalf("missing post permission: %v, posted %v", err, posted)
	}
	q.CGPreflightPostEventAccess = func() bool { return true }
	i.retryRelease()
	if i.holding() || i.pendingRelease || !slices.Equal(posted, []uintptr{darwinLeftUp, darwinKeyUp}) {
		t.Fatalf("cleanup after unrelated TCC revocation: posted %v", posted)
	}
	// A final cleanup event can coincide with loss of the takeover listener.
	a.CGPreflightScreenCaptureAccess = func() bool { return true }
	a.AXIsProcessTrusted = func() bool { return true }
	q.CGPreflightListenEventAccess = func() bool { return true }
	q.override = &i.override
	q.override.active.Store(true)
	q.CGEventPost = func(uint32, uintptr) { q.override.active.Store(false) }
	i.keys[darwinCommand], i.pendingRelease = true, true
	err := i.batch(t.Context(), func() error { t.Fatal("input after loss of listener during cleanup"); return nil })
	if !errors.Is(err, ErrDesktopInputPermissionRequired) || i.holding() || i.pendingRelease {
		t.Fatalf("listener loss during cleanup: %v", err)
	}
}

// Exercise the real callback ABI with fake event metadata and a mock run
// loop. No tap is installed and no local keyboard state is sampled.
func TestDarwinInputEmergencyTap(t *testing.T) {
	d, _ := newDarwinInputTest(t)
	api := darwinInputAPI{desktop: testDarwinAPI(t)}
	darwinTestSession(t, api.desktop)
	var callback func(uintptr, uint32, uintptr, uintptr) uintptr
	var cookie, ports uintptr
	api.CGEventTapCreate = func(location, placement, options uint32, mask uint64, cb, id uintptr) uintptr {
		if location != 1 || placement != 0 || options != 1 {
			t.Fatal("incorrect session listener")
		}
		if ports == 0 && mask != 1<<darwinKeyDown {
			t.Fatal("key-down listener can silently degrade to mouse-only")
		}
		if ports == 1 && (mask&(1<<darwinKeyDown) != 0 || mask&(1<<darwinLeftDragged) == 0 || mask&(1<<darwinScroll) == 0) {
			t.Fatal("unexpected activity mask")
		}
		ports++
		purego.RegisterFunc(&callback, cb)
		cookie = id
		return ports
	}
	api.CGEventGetFlags = func(uintptr) uint64 { return darwinEmergencyFlags }
	api.CGEventGetIntegerValueField = func(e uintptr, field uint32) int64 {
		switch {
		case field == darwinSourceData && e == 1:
			return darwinInputTag
		case field == darwinKeyField:
			return darwinBackspace
		}
		return 0
	}
	api.CGPreflightListenEventAccess = func() bool { return true }
	api.CGPreflightPostEventAccess = func() bool { return true }
	api.CGEventTapIsEnabled = func(uintptr) bool { return true }
	var reenabled int
	api.CGEventTapEnable = func(_ uintptr, enable bool) {
		if enable {
			reenabled++
		}
	}
	api.CFMachPortCreateRunLoopSource = func(uintptr, uintptr, int) uintptr { return 2 }
	api.CFRunLoopGetCurrent = func() uintptr { return 3 }
	api.CFStringCreateWithCString = func(uintptr, string, uint32) uintptr { return 4 }
	api.CFRunLoopAddSource = func(uintptr, uintptr, uintptr) {}
	api.CFRunLoopRemoveSource = func(uintptr, uintptr, uintptr) {}
	api.CFMachPortInvalidate = func(uintptr) {}
	var releases, calls int
	api.CFRelease = func(uintptr) { releases++ }
	api.CFRunLoopRunInMode = func(_ uintptr, _ float64, returnAfterSource bool) int32 {
		calls++
		if !returnAfterSource {
			t.Fatal("callback delivery delayed until idle timeout")
		}
		switch calls {
		case 1:
			if callback(0, darwinKeyDown, 1, cookie) != 1 {
				t.Fatal("listener filtered input")
			}
		case 2:
			if d.ControlOwner() != "agent" {
				t.Fatal("synthetic shortcut triggered takeover")
			}
			callback(0, darwinMouseMoved, 2, cookie)
		case 3:
			if d.ControlOwner() != "agent" {
				t.Fatal("ordinary motion triggered idle takeover")
			}
			callback(0, darwinKeyDown, 2, cookie)
			callback(0, darwinKeyUp, 2, cookie)
		case 4:
			if d.ControlOwner() != "manual" || d.CachedState().ControlEpoch != 2 {
				t.Fatal("brief emergency shortcut missed while idle")
			}
			callback(0, 0xfffffffe, 0, cookie)
		default:
			d.cancel()
		}
		return 4
	}
	var input darwinInput
	d.runDarwinTap(&api, &input, func() { close(input.override.startup()) })
	if _, loaded := darwinTaps.Load(cookie); loaded || releases != 5 || reenabled != 2 || input.override.active.Load() {
		t.Fatalf("listener cleanup: registered=%v releases=%d reenabled=%v active=%v", loaded, releases, reenabled, input.override.active.Load())
	}
}

func TestDarwinInputListenerDenial(t *testing.T) {
	d, _ := newDarwinInputTest(t)
	var api darwinInputAPI
	api.CFRunLoopGetCurrent = func() uintptr { return 1 }
	api.CFStringCreateWithCString = func(uintptr, string, uint32) uintptr { return 2 }
	api.CFRelease = func(uintptr) {}
	var cookie uintptr
	api.CGEventTapCreate = func(_, _, _ uint32, _ uint64, _, id uintptr) uintptr {
		cookie = id
		return 0
	}
	var input darwinInput
	d.runDarwinTap(&api, &input, func() { t.Fatal("input enabled without emergency keyboard listener") })
	if _, loaded := darwinTaps.Load(cookie); cookie == 0 || loaded || input.override.active.Load() {
		t.Fatal("failed listener left an active or registered callback")
	}
}
