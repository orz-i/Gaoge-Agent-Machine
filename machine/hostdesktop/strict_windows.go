//go:build windows

package hostdesktop

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func nativeStrictPlatform() *strictPlatform {
	return &strictPlatform{inspect: inspectWindows, open: func(needs strictNeeds) strictNative {
		return &hostWindowsDriver{held: make(map[hostHeldInput]struct{}), strictShared: needs.shared}
	}}
}

func inspectWindows(ctx context.Context, needs strictNeeds) (strictStatus, error) {
	var status strictStatus
	if err := ctx.Err(); err != nil {
		return status, err
	}
	ensureHostDPI()
	if isDesktopLocked() || hostCall(hostUser32, "GetDesktopWindow") == 0 {
		return status, ErrDesktopLocked
	}
	session, err := windowsLogin()
	if err != nil {
		return status, err
	}
	status.instance = fmt.Sprintf("wts-%d", session)
	status.displays, err = strictWindowsDisplays()
	if err != nil {
		return status, err
	}
	status.windows, status.screenshot = needs.windows, needs.screenshot
	if needs.tree || needs.shared {
		status.denied = withStrictUIA(ctx, func(*uiaObject) error { return nil })
		status.tree = needs.tree && status.denied == nil
		if needs.shared && status.denied == nil {
			_, status.shared = hostInputTick()
			if !status.shared {
				status.denied = hostWindowsError("GetLastInputInfo")
			}
		}
	}
	return status, ctx.Err()
}

// OpenInputDesktop alone can succeed in a disconnected RDP session.
func windowsLogin() (uint32, error) {
	var session, count uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session); err != nil {
		return 0, err
	}
	var entries *windows.WTS_SESSION_INFO
	if err := windows.WTSEnumerateSessions(0, 0, 1, &entries, &count); err != nil {
		return 0, err
	}
	defer windows.WTSFreeMemory(uintptr(unsafe.Pointer(entries)))
	for _, entry := range unsafe.Slice(entries, count) {
		if session != 0 && entry.SessionID == session && entry.State == windows.WTSActive {
			return session, nil
		}
	}
	return 0, ErrDesktopLocked
}

// DISPLAY_DEVICEW with EDD_GET_DEVICE_INTERFACE_NAME identifies the monitor
// behind a GDI source. The legacy enumeration ordinal can be reused on unplug.
type windowsDisplayDevice struct {
	size   uint32
	name   [32]uint16
	label  [128]uint16
	flags  uint32
	device [128]uint16
	key    [128]uint16
}

func strictWindowsDisplays() ([]v1.DesktopDisplay, error) {
	var awareness uint32
	if result, exists := hostOptionalCall(hostShcore, "GetProcessDpiAwareness", 0, uintptr(unsafe.Pointer(&awareness))); !exists || result != 0 || awareness != 2 {
		return nil, ErrHostDesktopUnsupported
	}
	monitors, err := windowsMonitors(true)
	if err != nil {
		return nil, err
	}
	var displays []v1.DesktopDisplay
	for _, d := range monitors {
		name, err := windows.UTF16PtrFromString(d.Name)
		if err != nil {
			return nil, err
		}
		var device windowsDisplayDevice
		device.size = uint32(unsafe.Sizeof(device))
		if hostCall(hostUser32, "EnumDisplayDevicesW", uintptr(unsafe.Pointer(name)), 0, uintptr(unsafe.Pointer(&device)), 1) == 0 {
			continue
		}
		if id, ok := device.source(d.Name); ok {
			d.ID = id
			displays = append(displays, d)
		}
	}
	return displays, nil
}

func (d *windowsDisplayDevice) source(name string) (string, bool) {
	id := windows.UTF16ToString(d.device[:])
	if name == "" || id == "" || d.flags&1 == 0 {
		return "", false
	}
	return strictDisplayID(name + "\x00" + id), true
}

func (w *hostWindowsDriver) startOverride(d *HostDesktop) error {
	initial, ok := hostInputTick()
	if !ok {
		return hostWindowsError("GetLastInputInfo")
	}
	w.observedTick = initial
	stop, err := startHostEmergencyHotkey(d)
	if err == nil {
		w.hotkeyStop = stop
		d.workers.Go(func() { d.monitorHostOverride(w) })
	}
	return err
}

func (w *hostWindowsDriver) overrideReady() bool {
	return w.hotkeyStop != nil
}

func (*hostWindowsDriver) processStart(pid int) (int64, error) {
	return windowsInputProcess(uint32(pid))
}

// A fenced mutation calls Binding again on this thread. Use nested MTA
// initialization instead of queueing on the UIA worker that owns the node.
func withStrictUIA(ctx context.Context, run func(*uiaObject) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := uiaHRESULT(hostCall(hostOLE32, "CoInitializeEx", 0, 0)); err != nil {
		return errors.Join(ErrDesktopAccessibilityUnavailable, err)
	}
	defer hostCall(hostOLE32, "CoUninitialize")
	object, err := uiaNew(&uiaClass8, &uiaIID2)
	if err != nil {
		return errors.Join(ErrDesktopAccessibilityUnavailable, err)
	}
	object, err = uiaSetTimeouts(object)
	if err != nil {
		return errors.Join(ErrDesktopAccessibilityUnavailable, err)
	}
	defer uiaFree(object)
	return run(object)
}

// Refuse a foreign user, higher integrity level, or unqueryable token. A
// failed token query in legacy window metadata cannot prove UIPI eligibility.
func windowsInputProcess(pid uint32) (int64, error) {
	p, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return 0, err
	}
	defer hostCloseHandle(p)
	var start, end, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(p, &start, &end, &kernel, &user); err != nil {
		return 0, err
	}
	var token windows.Token
	if err := windows.OpenProcessToken(p, windows.TOKEN_QUERY, &token); err != nil {
		return 0, err
	}
	defer hostCloseHandle(windows.Handle(token))
	self := windows.GetCurrentProcessToken()
	owner, err := token.GetTokenUser()
	if err != nil {
		return 0, err
	}
	caller, err := self.GetTokenUser()
	if err != nil {
		return 0, err
	}
	if !caller.User.Sid.Equals(owner.User.Sid) || !windowsIntegrityAllows(self, token) {
		return 0, ErrDesktopInputBlocked
	}
	return start.Nanoseconds(), nil
}

func windowsIntegrityAllows(self, target windows.Token) bool {
	level := func(t windows.Token) uint32 {
		var buf [256]byte
		var size uint32
		if windows.GetTokenInformation(t, windows.TokenIntegrityLevel, &buf[0], uint32(len(buf)), &size) != nil {
			return 0
		}
		sid := (*windows.Tokenmandatorylabel)(unsafe.Pointer(&buf[0])).Label.Sid
		if sid == nil || !sid.IsValid() || sid.SubAuthorityCount() == 0 {
			return 0
		}
		return sid.SubAuthority(uint32(sid.SubAuthorityCount() - 1))
	}
	other := level(target)
	return other > 0 && other <= level(self)
}

func windowsPID(hwnd uintptr) int {
	var pid uint32
	if hostCall(hostUser32, "GetWindowThreadProcessId", hwnd, uintptr(unsafe.Pointer(&pid))) == 0 {
		return 0
	}
	return int(pid)
}

func strictHWND(w v1.DesktopWindow) (uintptr, error) {
	hwnd := uintptr(parseHostWindowID(w.ID, 0))
	if hwnd == 0 || fmt.Sprintf("0x%x", hwnd) != w.ID || windowsPID(hwnd) != w.PID || hostWindowExcluded(hwnd) ||
		hostCall(hostUser32, "IsWindowEnabled", hwnd) == 0 || hostCall(hostUser32, "IsIconic", hwnd) != 0 ||
		hostCall(hostUser32, "GetAncestor", hwnd, 2) != hwnd || hostCall(hostUser32, "GetLastActivePopup", hwnd) != hwnd {
		return 0, v1.ErrElementStale
	}
	if r, ok := hostWindowBounds(hwnd); !ok || r != w.Bounds {
		return 0, v1.ErrElementStale
	}
	return hwnd, nil
}
