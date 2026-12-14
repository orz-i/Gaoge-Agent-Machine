//go:build windows

package hostdesktop

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/desktop"
)

var (
	hostUser32   = windows.NewLazySystemDLL("user32.dll")
	hostGDI32    = windows.NewLazySystemDLL("gdi32.dll")
	hostDWM      = windows.NewLazySystemDLL("dwmapi.dll")
	hostShcore   = windows.NewLazySystemDLL("shcore.dll")
	hostKernel32 = windows.NewLazySystemDLL("kernel32.dll")
)

type (
	hostWinPoint struct{ x, y int32 }
	hostWinRect  struct{ left, top, right, bottom int32 }
)

//go:uintptrescapes
func hostCall(dll *windows.LazyDLL, name string, args ...uintptr) uintptr {
	result, _, _ := dll.NewProc(name).Call(args...) //nolint:errcheck // Win32 return values define success; GetLastError may be stale even after success.
	return result
}

//go:uintptrescapes
func hostOptionalCall(dll *windows.LazyDLL, name string, args ...uintptr) (uintptr, bool) {
	proc := dll.NewProc(name)
	if proc.Find() != nil {
		return 0, false
	}
	result, _, _ := proc.Call(args...) //nolint:errcheck // Each API's documented return value defines success, not the unconditionally returned GetLastError.
	return result, true
}

func isDesktopLocked() bool {
	desktop := hostCall(hostUser32, "OpenInputDesktop", 0, 0, 1) // DESKTOP_READOBJECTS
	if desktop == 0 {
		return true
	}
	defer hostCall(hostUser32, "CloseDesktop", desktop)
	// A readable secure desktop is still unavailable to a process attached to
	// Default. Never capture the old desktop while the lock screen is active.
	var name [256]uint16
	var size uint32
	if hostCall(hostUser32, "GetUserObjectInformationW", desktop, 2, uintptr(unsafe.Pointer(&name[0])), uintptr(unsafe.Sizeof(name)), uintptr(unsafe.Pointer(&size))) == 0 {
		return true
	}
	return windows.UTF16ToString(name[:]) != "Default"
}

func HostDesktopAvailable() bool {
	var session uint32
	if windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session) != nil || session == 0 {
		return false
	}
	return !isDesktopLocked() && hostCall(hostUser32, "GetDesktopWindow") != 0
}

type hostWindowsDriver struct {
	mu           sync.Mutex
	held         map[hostHeldInput]struct{}
	injectedAt   time.Time
	injectedPos  hostWinPoint
	injectedTick uint32
	strictShared bool
	observedTick uint32
	hotkeyStop   func() error
	a11yOnce     sync.Once
	a11y         hostDesktopAccessibilityDriver
}

func (w *hostWindowsDriver) accessibility() hostDesktopAccessibilityDriver {
	w.a11yOnce.Do(func() { w.a11y = newHostDesktopAccessibilityDriver() })
	return w.a11y
}

func StartHostDesktop(ctx context.Context, opts HostDesktopOptions) (*HostDesktop, error) {
	if !HostDesktopAvailable() {
		return nil, ErrDesktopLocked
	}
	ensureHostDPI()
	driver := &hostWindowsDriver{held: make(map[hostHeldInput]struct{})}
	d, err := newHostDesktop(ctx, opts, driver)
	if err != nil {
		return nil, err
	}
	stop, err := startHostEmergencyHotkey(d)
	if err != nil {
		if cleanup := d.Close(); cleanup != nil {
			err = errors.Join(err, &desktop.CleanupError{Err: cleanup})
		}
		return nil, err
	}
	driver.hotkeyStop = stop
	d.workers.Go(func() { d.monitorHostOverride(driver) })
	d.closeOnContext()
	return d, nil
}

// closeOnContext is started after all platform workers have been registered.
func (d *HostDesktop) closeOnContext() {
	go func() {
		<-d.ctx.Done()
		d.Close() //nolint:errcheck // Close caches release and platform cleanup errors for the session owner.
	}()
}

func (*hostWindowsDriver) displays() ([]v1.DesktopDisplay, error) { return EnumDisplays() }

func (*hostWindowsDriver) windows(displays []v1.DesktopDisplay) (*v1.DesktopWindow, []v1.DesktopWindow, error) {
	if isDesktopLocked() {
		return nil, nil, ErrDesktopLocked
	}
	return ListVisibleWindows(displays)
}

func (*hostWindowsDriver) capture(_ context.Context, display v1.DesktopDisplay, w, h int, format string, quality int, previous *uint64) (hostDesktopFrame, error) {
	if previous == nil {
		data, width, height, hash, err := captureDisplay(display, w, h, format, quality)
		return hostDesktopFrame{data: data, width: width, height: height, hash: hash}, err
	}
	return captureHostDisplay(display, w, h, format, quality, previous)
}

func (*hostWindowsDriver) captureRegion(_ context.Context, display v1.DesktopDisplay, crop *v1.DesktopRect, w, h int, format string, quality int, previous *uint64) (hostDesktopFrame, error) {
	return captureHostDisplayRegion(display, crop, w, h, format, quality, previous)
}

func (w *hostWindowsDriver) close() error {
	if w.hotkeyStop != nil {
		return w.hotkeyStop()
	}
	return nil
}

func hostWindowsError(operation string) error {
	return fmt.Errorf("windows desktop: %s failed", operation)
}
