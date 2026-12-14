//go:build darwin

package hostdesktop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/desktop"
)

// AX's public window list alone cannot prove CGWindowID. Resolve the optional
// bridge separately so an unavailable symbol disables only tree and input.
type strictAX struct {
	*darwinAPI
	windowNumber                     func(uintptr, *uint32) int32
	AXUIElementCopyElementAtPosition func(uintptr, float32, float32, *uintptr) int32
}

var strictAXBindings = sync.OnceValues(func() (*strictAX, error) {
	a, err := darwinNative()
	if err != nil {
		return nil, err
	}
	h, err := darwinFramework("ApplicationServices")
	if err != nil {
		return nil, err
	}
	number, err := purego.Dlsym(h, "_AXUIElementGetWindow")
	if err != nil {
		return nil, err
	}
	hit, err := purego.Dlsym(h, "AXUIElementCopyElementAtPosition")
	if err != nil {
		return nil, err
	}
	ax := &strictAX{darwinAPI: a}
	purego.RegisterFunc(&ax.windowNumber, number)
	purego.RegisterFunc(&ax.AXUIElementCopyElementAtPosition, hit)
	return ax, nil
})

func nativeStrictPlatform() *strictPlatform {
	return &strictPlatform{inspect: inspectDarwin, open: func(needs strictNeeds) strictNative {
		return &strictDarwin{useAX: needs.tree || needs.shared}
	}}
}

type strictDarwin struct {
	hostDarwinDriver
	useAX    bool
	pins     strictAXPins
	focusTag uint64
	hitTag   uint64
}

func (d *strictDarwin) close() error {
	d.pins.clear(true)
	return d.hostDarwinDriver.close()
}

func (d *strictDarwin) discardFocus() { d.pins.clear(false) }

// A negotiated screenshot owns its SCDisplay filter. A late completion may
// unwind after a forced close without sharing or reviving a session filter.
func (*strictDarwin) capture(ctx context.Context, d v1.DesktopDisplay, width, height int, format string, quality int, previous *uint64) (hostDesktopFrame, error) {
	local := hostDarwinDriver{strictFrame: true}
	frame, err := local.capture(ctx, d, width, height, format, quality, previous)
	return frame, errors.Join(err, local.close())
}

type darwinSecurity struct {
	SessionGetInfo func(uint32, *uint32, *uint32) int32
}

var securityBindings = sync.OnceValues(func() (*darwinSecurity, error) {
	var api darwinSecurity
	return &api, bindDarwinFunctions("Security", &api)
})

func inspectDarwin(ctx context.Context, needs strictNeeds) (strictStatus, error) {
	var status strictStatus
	if err := ctx.Err(); err != nil {
		return status, err
	}
	a, err := darwinNative()
	if err != nil {
		return status, err
	}
	// Quartz window identities and titles also require recording access.
	if err := a.captureReady(); err != nil {
		return status, err
	}
	security, err := securityBindings()
	if err != nil {
		return status, err
	}
	status.instance, status.displays, err = a.strictMonitors(security)
	if err != nil {
		return strictStatus{}, err
	}
	status.windows = needs.windows
	if needs.screenshot {
		status.denied = darwinScreenshotReady()
		status.screenshot = status.denied == nil
	}
	if needs.tree || needs.shared {
		status.inspectAX(a, needs)
	}
	return status, ctx.Err()
}

func (s *strictStatus) inspectAX(a *darwinAPI, needs strictNeeds) {
	if !a.AXIsProcessTrusted() {
		s.denied = errors.Join(s.denied, ErrDesktopInputPermissionRequired)
		return
	}
	if _, err := strictAXBindings(); err != nil {
		s.denied = errors.Join(s.denied, ErrDesktopAccessibilityUnavailable, err)
		return
	}
	s.tree = needs.tree
	if needs.shared {
		err := darwinInputReady()
		s.shared = err == nil
		s.denied = errors.Join(s.denied, err)
	}
}

func (a *darwinAPI) strictMonitors(api *darwinSecurity) (string, []v1.DesktopDisplay, error) {
	// Security/AuthSession.h, callerSecuritySession and sessionHasGraphicAccess.
	var id, flags uint32
	if code := api.SessionGetInfo(^uint32(0), &id, &flags); code != 0 {
		return "", nil, fmt.Errorf("%w: SessionGetInfo (%d)", ErrDesktopLocked, code)
	}
	if id == 0 || flags&0x10 == 0 {
		return "", nil, ErrDesktopLocked
	}
	monitors, err := a.monitors()
	if err != nil {
		return "", nil, err
	}
	instance := fmt.Sprintf("console-%d-%d", os.Geteuid(), id)
	displays := make([]v1.DesktopDisplay, 0, len(monitors))
	for _, m := range monitors {
		m.ID = a.strictDisplayID(m.nativeID)
		displays = append(displays, m.DesktopDisplay)
	}
	return instance, displays, nil
}

func (a *darwinAPI) strictDisplayID(id uint32) string {
	identity := fmt.Sprintf("%d/%d/%d/%d/%d", id, a.CGDisplayUnitNumber(id), a.CGDisplayVendorNumber(id), a.CGDisplayModelNumber(id), a.CGDisplaySerialNumber(id))
	return strictDisplayID(identity)
}

func (d *strictDarwin) startOverride(host *HostDesktop) error {
	host.workers.Go(host.monitorDarwinOverride)
	return d.override.wait(host.ctx)
}

func (d *strictDarwin) overrideReady() bool {
	api, err := darwinInputBindings()
	return err == nil && d.override.live(api)
}

func (*strictDarwin) processStart(pid int) (int64, error) {
	info, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || info == nil || int(info.Proc.P_pid) != pid {
		return 0, errors.Join(v1.ErrElementStale, err)
	}
	return info.Proc.P_starttime.Nano(), nil
}

func (*strictDarwin) accessibility() hostDesktopAccessibilityDriver {
	ax, err := strictAXBindings()
	if err != nil {
		return unsupportedDesktopAccessibility{}
	}
	return &strictDarwinAccessibility{hostDarwinAccessibility: hostDarwinAccessibility{api: ax.darwinAPI}, ax: ax}
}

// Do not report the first visible window as focused when AX is unavailable.
func (d *strictDarwin) windows(displays []v1.DesktopDisplay) (*v1.DesktopWindow, []v1.DesktopWindow, error) {
	a, err := darwinNative()
	if err != nil {
		return nil, nil, err
	}
	items, err := a.visibleWindows(displays)
	if err != nil || !d.useAX {
		return nil, items, err
	}
	if !a.AXIsProcessTrusted() {
		return nil, nil, ErrDesktopInputPermissionRequired
	}
	ax, err := strictAXBindings()
	if err != nil {
		return nil, nil, errors.Join(ErrDesktopAccessibilityUnavailable, err)
	}
	pid, id, err := ax.focusedIdentity()
	if err != nil {
		_, err = unavailableFocus(desktop.Target{}, err)
		return nil, items, err
	}
	return activeDarwinWindow(items, pid, id), items, nil
}

func activeDarwinWindow(items []v1.DesktopWindow, pid int, id string) *v1.DesktopWindow {
	for i := range items {
		if items[i].PID == pid && items[i].ID == id {
			items[i].Active = true
			return &items[i]
		}
	}
	return nil
}

func (a *strictAX) pid(node uintptr) (int, error) {
	if !a.is(node, a.AXUIElementGetTypeID()) {
		return 0, v1.ErrElementStale
	}
	var pid int32
	if err := darwinAXError(a.AXUIElementGetPid(node, &pid)); err != nil || pid <= 0 {
		return 0, staleAXTarget(err)
	}
	return int(pid), nil
}

func (a *strictAX) identity(node uintptr) (int, string, error) {
	pid, err := a.pid(node)
	if err != nil {
		return 0, "", err
	}
	var number uint32
	if err := darwinAXError(a.windowNumber(node, &number)); err != nil || number == 0 {
		return 0, "", staleAXTarget(err)
	}
	return pid, strconv.FormatUint(uint64(number), 10), nil
}

func (a *strictAX) focusedIdentity() (int, string, error) {
	system := a.AXUIElementCreateSystemWide()
	if system == 0 {
		return 0, "", v1.ErrElementStale
	}
	defer a.CFRelease(system)
	app, err := a.required(system, "AXFocusedApplication")
	if err != nil {
		return 0, "", err
	}
	defer a.CFRelease(app)
	win, err := a.required(app, "AXFocusedWindow")
	if err != nil {
		return 0, "", err
	}
	defer a.CFRelease(win)
	return a.identity(win)
}

func (a *strictAX) required(node uintptr, attr string) (uintptr, error) {
	a.AXUIElementSetMessagingTimeout(node, 0.35)
	value, err := a.axCopy(node, attr)
	if err != nil || !a.is(value, a.AXUIElementGetTypeID()) {
		if value != 0 {
			a.CFRelease(value)
		}
		return 0, staleAXTarget(err)
	}
	return value, nil
}

func (driver *strictDarwin) inputFocus(ctx context.Context, d v1.DesktopDisplay, w v1.DesktopWindow, t desktop.Target) (string, error) {
	ax, err := strictAXBindings()
	if err != nil {
		return "", errors.Join(desktop.ErrEvidenceLost, err)
	}
	return ax.focus(ctx, driver, d, w, t)
}

func (a *strictAX) focus(ctx context.Context, driver *strictDarwin, d v1.DesktopDisplay, w v1.DesktopWindow, t desktop.Target) (string, error) {
	system := a.AXUIElementCreateSystemWide()
	if system == 0 {
		return "", control.ErrStaleObservation
	}
	defer a.CFRelease(system)
	node, err := a.required(system, "AXFocusedUIElement")
	if err != nil {
		return "", err
	}
	defer a.CFRelease(node)
	if err := a.owns(node, w, false); err != nil {
		return "", err
	}
	n, err := a.readAXNode(node)
	if err != nil || !n.Focused {
		return "", errors.Join(control.ErrStaleObservation, err)
	}
	if !strictControlBounds(n.Bounds, w.Bounds, d) {
		return "", control.ErrStaleObservation
	}
	if t.Action.Kind != "" {
		if err := a.eligible(node, n, t); err != nil {
			return "", err
		}
	}
	return driver.identity(ctx, a, node, n, &driver.focusTag)
}

func (d *strictDarwin) identity(ctx context.Context, a *strictAX, node uintptr, n darwinAXNode, tag *uint64) (string, error) {
	*tag = d.pins.pin(a.darwinAPI, node, *tag)
	if *tag == 0 {
		return "", ErrClosed
	}
	return fmt.Sprintf("%d/%q/%q/%v", *tag, n.PlatformRole, n.AutomationID, n.Bounds), ctx.Err()
}

func (a *strictAX) eligible(node uintptr, n darwinAXNode, t desktop.Target) error {
	input, err := darwinInputBindings()
	if err != nil {
		return errors.Join(desktop.ErrEvidenceLost, err)
	}
	if input.CGEventSourceFlagsState(darwinHIDState)&darwinModifiers != 0 {
		return ErrDesktopHotkeyBlocked
	}
	for button := range uint32(3) {
		if input.CGEventSourceButtonState(darwinHIDState, button) {
			return ErrDesktopHotkeyBlocked
		}
	}
	if t.Action.Kind == "click" {
		return nil
	}
	if !n.Enabled || !n.enabledKnown || n.Password || t.Action.Kind == "type" && !a.axCapabilities(node, &n).writable {
		return control.ErrStaleObservation
	}
	return nil
}

func (d *strictDarwin) hitTarget(ctx context.Context, w v1.DesktopWindow, x, y int) (string, error) {
	a, err := strictAXBindings()
	if err != nil {
		return "", errors.Join(desktop.ErrEvidenceLost, err)
	}
	system := a.AXUIElementCreateSystemWide()
	if system == 0 {
		return "", control.ErrStaleObservation
	}
	defer a.CFRelease(system)
	a.AXUIElementSetMessagingTimeout(system, 0.35)
	var node uintptr
	code := a.AXUIElementCopyElementAtPosition(system, float32(x), float32(y), &node)
	if code != 0 || node == 0 {
		return "", errors.Join(control.ErrStaleObservation, darwinAXError(code))
	}
	defer a.CFRelease(node)
	if err := a.owns(node, w, false); err != nil {
		return "", err
	}
	n, err := a.readAXNode(node)
	if err != nil || !n.Enabled || !n.enabledKnown || n.Password || !containsPoint(n.Bounds, x, y) {
		return "", errors.Join(control.ErrStaleObservation, err)
	}
	return d.identity(ctx, a, node, n, &d.hitTag)
}
