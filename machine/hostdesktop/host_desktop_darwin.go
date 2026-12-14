//go:build darwin

package hostdesktop

import (
	"context"
	"errors"
	"os"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

type hostDarwinDriver struct {
	darwinInput
	filter      darwinCaptureFilter // serialized by HostDesktop.captureGate
	strictFrame bool
}

// Session, Screen Recording and Accessibility can all change after startup.
// Check them at the point of use, without requesting any authorization.
func (a *darwinAPI) consoleReady(uid int) error {
	session := a.CGSessionCopyCurrentDictionary()
	if session == 0 {
		return ErrDesktopLocked
	}
	defer a.CFRelease(session)
	get := func(key string) uintptr { return a.CFDictionaryGetValue(session, a.keys[key]) }
	onConsole, _ := a.boolean(get("kCGSSessionOnConsoleKey"))
	loggedIn, _ := a.boolean(get("kCGSessionLoginDoneKey"))
	user, ok := a.number(get("kCGSSessionUserIDKey"))
	if !onConsole || !loggedIn || !ok || user <= 0 || user != float64(uid) {
		return ErrDesktopLocked
	}
	// WindowServer adds this key when locked. On-console stays true while
	// the same user is looking at the lock screen.
	if key := get("CGSSessionScreenIsLocked"); key != 0 {
		if locked, known := a.boolean(key); !known || locked {
			return ErrDesktopLocked
		}
	}
	return nil
}

func (a *darwinAPI) captureReady() error {
	return a.permissions(os.Geteuid(), false)
}

func (a *darwinAPI) permissions(uid int, input bool) error {
	if err := a.consoleReady(uid); err != nil {
		return err
	}
	if !a.CGPreflightScreenCaptureAccess() {
		return ErrDesktopCapturePermissionRequired
	}
	if input && !a.AXIsProcessTrusted() {
		return ErrDesktopInputPermissionRequired
	}
	return nil
}

func darwinPreviewReady() error {
	a, err := darwinNative()
	if err != nil {
		return err
	}
	if err := a.captureReady(); err != nil {
		return err
	}
	return darwinScreenshotReady()
}

func HostDesktopAvailable() bool {
	if darwinPreviewReady() != nil {
		return false
	}
	displays, err := EnumDisplays()
	return err == nil && len(displays) > 0
}

func StartHostDesktop(ctx context.Context, opts HostDesktopOptions) (*HostDesktop, error) {
	if ctx == nil {
		return nil, errors.New("desktop context is required")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := darwinPreviewReady(); err != nil {
		return nil, err
	}
	// Screen recording permits preview even when AX and input are unavailable.
	if err := darwinInputReady(); err != nil && !errors.Is(err, ErrDesktopInputPermissionRequired) {
		return nil, err
	}
	driver := &hostDarwinDriver{}
	d, err := newHostDesktop(ctx, opts, driver)
	if err != nil {
		return nil, err
	}
	d.workers.Go(func() { d.monitorDarwinOverride() })
	context.AfterFunc(d.ctx, func() {
		d.Close() //nolint:errcheck // Close caches cleanup errors for the session owner.
	})
	return d, nil
}

func (d *hostDarwinDriver) accessibility() hostDesktopAccessibilityDriver {
	return newHostDesktopAccessibilityDriver(&d.darwinInput)
}

func (*hostDarwinDriver) displays() ([]v1.DesktopDisplay, error) { return EnumDisplays() }

func (*hostDarwinDriver) windows(displays []v1.DesktopDisplay) (*v1.DesktopWindow, []v1.DesktopWindow, error) {
	return ListVisibleWindows(displays)
}

func (d *hostDarwinDriver) close() error {
	if d.filter.ref != 0 {
		defer darwinPool()()
		d.filter.clear()
	}
	return nil
}
