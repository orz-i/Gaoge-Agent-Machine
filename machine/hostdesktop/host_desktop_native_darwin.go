//go:build darwin

package hostdesktop

import (
	"fmt"
	"math"
	"reflect"
	"strings"
	"sync"
	"unicode/utf16"
	"unsafe"

	"github.com/ebitengine/purego"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

var darwinFrameworks = struct {
	sync.Mutex
	handles map[string]uintptr
}{handles: make(map[string]uintptr)}

// Native call sites and completion blocks outlive individual desktop sessions.
// Keep one handle per system framework for the lifetime of this process.
func darwinFramework(name string) (uintptr, error) {
	if name == "" || strings.ContainsAny(name, "/.\x00") {
		return 0, fmt.Errorf("invalid macOS framework name %q", name)
	}
	darwinFrameworks.Lock()
	defer darwinFrameworks.Unlock()
	if h := darwinFrameworks.handles[name]; h != 0 {
		return h, nil
	}
	path := "/System/Library/Frameworks/" + name + ".framework/" + name
	h, err := purego.Dlopen(path, purego.RTLD_LOCAL|purego.RTLD_NOW)
	if err == nil {
		darwinFrameworks.handles[name] = h
	}
	return h, err
}

// Function fields use the exact C symbol names. Check dlsym explicitly so an
// unsupported OS returns a startup error instead of a RegisterLibFunc panic.
func bindDarwinFunctions(framework string, table any) error {
	handle, err := darwinFramework(framework)
	if err != nil {
		return err
	}
	fields := reflect.ValueOf(table).Elem()
	for i := range fields.NumField() {
		name := fields.Type().Field(i).Name
		sym, err := purego.Dlsym(handle, name)
		if err != nil {
			return fmt.Errorf("macOS desktop: resolve %s: %w", name, err)
		}
		purego.RegisterFunc(fields.Field(i).Addr().Interface(), sym)
	}
	return nil
}

// CGRect is four CGFloats, passed in floating-point registers on arm64 and
// via memory on amd64. Let purego handle both ABIs using the actual struct.
type darwinRect struct{ X, Y, Width, Height float64 }

func (r darwinRect) desktop() (v1.DesktopRect, bool) {
	for _, v := range [...]float64{r.X, r.Y, r.Width, r.Height} {
		if math.IsNaN(v) || math.Abs(v) > math.MaxInt32 {
			return v1.DesktopRect{}, false
		}
	}
	b := v1.DesktopRect{X: int(math.Round(r.X)), Y: int(math.Round(r.Y)), Width: int(math.Round(r.Width)), Height: int(math.Round(r.Height))}
	return b, b.Width > 0 && b.Height > 0
}

type darwinCFRange struct{ Location, Length int }

type darwinCF struct {
	CFRelease               func(uintptr)
	CFRetain                func(uintptr) uintptr
	CFHash                  func(uintptr) uintptr
	CFEqual                 func(uintptr, uintptr) bool
	CFGetTypeID             func(uintptr) uintptr
	CFArrayGetTypeID        func() uintptr
	CFArrayGetCount         func(uintptr) int
	CFArrayGetValueAtIndex  func(uintptr, int) uintptr
	CFArrayCreate           func(uintptr, *uintptr, int, uintptr) uintptr
	CFDictionaryGetValue    func(uintptr, uintptr) uintptr
	CFDictionaryGetTypeID   func() uintptr
	CFStringGetTypeID       func() uintptr
	CFStringCreateWithBytes func(uintptr, *byte, int, uint32, bool) uintptr
	CFStringGetLength       func(uintptr) int
	CFStringGetCharacters   func(uintptr, darwinCFRange, *uint16)
	CFNumberGetTypeID       func() uintptr
	CFNumberGetValue        func(uintptr, int, unsafe.Pointer) bool
	CFBooleanGetTypeID      func() uintptr
	CFBooleanGetValue       func(uintptr) bool
}

type darwinCG struct {
	CGSessionCopyCurrentDictionary         func() uintptr
	CGPreflightScreenCaptureAccess         func() bool
	CGGetActiveDisplayList                 func(uint32, *uint32, *uint32) int32
	CGDisplayBounds                        func(uint32) darwinRect
	CGDisplayUnitNumber                    func(uint32) uint32
	CGDisplayVendorNumber                  func(uint32) uint32
	CGDisplayModelNumber                   func(uint32) uint32
	CGDisplaySerialNumber                  func(uint32) uint32
	CGDisplayCopyDisplayMode               func(uint32) uintptr
	CGDisplayModeGetWidth                  func(uintptr) uintptr
	CGDisplayModeGetPixelWidth             func(uintptr) uintptr
	CGWindowListCopyWindowInfo             func(uint32, uint32) uintptr
	CGRectMakeWithDictionaryRepresentation func(uintptr, *darwinRect) bool
	CGImageGetWidth                        func(uintptr) uintptr
	CGImageGetHeight                       func(uintptr) uintptr
	CGColorSpaceCreateWithName             func(uintptr) uintptr
	CGBitmapContextCreate                  func(uintptr, uintptr, uintptr, uintptr, uintptr, uintptr, uint32) uintptr
	CGBitmapContextGetData                 func(uintptr) *byte
	CGContextDrawImage                     func(uintptr, darwinRect, uintptr)
}

type darwinAPI struct {
	darwinCF
	darwinCG
	darwinAX
	keys                            map[string]uintptr
	booleanTrue, booleanFalse, srgb uintptr
	attributes                      uintptr
}

var darwinNative = sync.OnceValues(func() (*darwinAPI, error) {
	a := &darwinAPI{keys: make(map[string]uintptr)}
	if err := bindDarwinFunctions("CoreFoundation", &a.darwinCF); err != nil {
		return nil, err
	}
	if err := bindDarwinFunctions("CoreGraphics", &a.darwinCG); err != nil {
		return nil, err
	}
	if err := bindDarwinFunctions("ApplicationServices", &a.darwinAX); err != nil {
		return nil, err
	}
	// These exported symbols are pointers to CF references. A typed dlsym
	// result keeps native pointers out of Go uintptr-to-pointer conversions.
	sym, err := purego.Dlsym(purego.RTLD_DEFAULT, "dlsym")
	if err != nil {
		return nil, err
	}
	var lookup func(uintptr, string) *uintptr
	purego.RegisterFunc(&lookup, sym)
	for _, k := range []struct{ framework, name string }{
		{"CoreFoundation", "kCFBooleanTrue"},
		{"CoreFoundation", "kCFBooleanFalse"},
		{"CoreGraphics", "kCGColorSpaceSRGB"},
		{"CoreGraphics", "kCGWindowNumber"},
		{"CoreGraphics", "kCGWindowLayer"},
		{"CoreGraphics", "kCGWindowAlpha"},
		{"CoreGraphics", "kCGWindowOwnerPID"},
		{"CoreGraphics", "kCGWindowOwnerName"},
		{"CoreGraphics", "kCGWindowName"},
		{"CoreGraphics", "kCGWindowBounds"},
		{"CoreGraphics", "kCGWindowIsOnscreen"},
	} {
		h, err := darwinFramework(k.framework)
		if err != nil {
			return nil, err
		}
		p := lookup(h, k.name)
		if p == nil || *p == 0 {
			return nil, fmt.Errorf("macOS desktop: missing %s", k.name)
		}
		a.keys[k.name] = *p
	}
	a.booleanTrue, a.booleanFalse, a.srgb = a.keys["kCFBooleanTrue"], a.keys["kCFBooleanFalse"], a.keys["kCGColorSpaceSRGB"]
	// The SDK defines session and AX keys as CFSTR literals. Only this fixed
	// vocabulary is interned. User-provided strings are owned by each call.
	keys := []string{
		"kCGSSessionOnConsoleKey", "kCGSessionLoginDoneKey", "kCGSSessionUserIDKey", "CGSSessionScreenIsLocked",
		"AXWindow", "AXTopLevelUIElement", "AXFocusedUIElement",
		"AXFocusedApplication", "AXFocusedWindow", "AXWindows", "AXChildren", "AXFrontmost", "AXRaise", "AXMain", "AXPress", "AXValue",
	}
	for _, k := range append(keys, darwinAXAttributes...) {
		if a.keys[k] == 0 {
			a.keys[k] = a.newString(k)
			if a.keys[k] == 0 {
				return nil, fmt.Errorf("macOS desktop: create %s key", k)
			}
		}
	}
	attrs := make([]uintptr, len(darwinAXAttributes))
	for i, attr := range darwinAXAttributes {
		attrs[i] = a.keys[attr]
	}
	a.attributes = a.CFArrayCreate(0, &attrs[0], len(attrs), 0)
	if a.attributes == 0 {
		return nil, fmt.Errorf("macOS desktop: create AX attribute list")
	}
	return a, nil
})

func (a *darwinAPI) newString(s string) uintptr {
	const utf8Encoding = 0x08000100
	return a.CFStringCreateWithBytes(0, unsafe.StringData(s), len(s), utf8Encoding, false)
}

func (a *darwinAPI) is(ref uintptr, typeID uintptr) bool {
	return ref != 0 && a.CFGetTypeID(ref) == typeID
}

// A CFString's length is in UTF-16 code units. Read at most two units per
// requested rune, even for applications exposing an entire document as text.
func (a *darwinAPI) text(ref uintptr, limit int) string {
	if !a.is(ref, a.CFStringGetTypeID()) || limit <= 0 {
		return ""
	}
	n := min(a.CFStringGetLength(ref), limit*2)
	if n <= 0 {
		return ""
	}
	units := make([]uint16, n)
	a.CFStringGetCharacters(ref, darwinCFRange{0, n}, &units[0])
	runes := utf16.Decode(units)
	return string(runes[:min(len(runes), limit)])
}

func (a *darwinAPI) number(ref uintptr) (float64, bool) {
	var n float64
	if !a.is(ref, a.CFNumberGetTypeID()) || !a.CFNumberGetValue(ref, 6, unsafe.Pointer(&n)) { // kCFNumberFloat64Type
		return 0, false
	}
	return n, !math.IsNaN(n) && !math.IsInf(n, 0)
}

func (a *darwinAPI) boolean(ref uintptr) (bool, bool) {
	if a.is(ref, a.CFBooleanGetTypeID()) {
		return a.CFBooleanGetValue(ref), true
	}
	n, ok := a.number(ref)
	return n != 0, ok
}
