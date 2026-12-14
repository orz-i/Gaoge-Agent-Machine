//go:build windows

package hostdesktop

import (
	"fmt"
	"sort"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

var hostDPIOnce sync.Once

var hostDisplayEnumeration struct {
	sync.Mutex
	displays []v1.DesktopDisplay
	strict   bool
}

var hostEnumDisplayCallback = syscall.NewCallback(func(monitor, _, _, _ uintptr) uintptr {
	if display, ok := hostMonitorDisplay(monitor, hostDisplayEnumeration.strict); ok {
		hostDisplayEnumeration.displays = append(hostDisplayEnumeration.displays, display)
	}
	return 1
})

func ensureHostDPI() {
	hostDPIOnce.Do(func() {
		if result, exists := hostOptionalCall(hostUser32, "SetProcessDpiAwarenessContext", ^uintptr(3)); exists && result != 0 {
			return
		}
		if result, exists := hostOptionalCall(hostShcore, "SetProcessDpiAwareness", 2); exists && result == 0 {
			return
		}
		hostCall(hostUser32, "SetProcessDPIAware")
	})
}

type hostMonitorInfo struct {
	size    uint32
	monitor hostWinRect
	work    hostWinRect
	flags   uint32
	device  [32]uint16
}

func hostMonitorDisplay(monitor uintptr, strict bool) (v1.DesktopDisplay, bool) {
	info := hostMonitorInfo{size: uint32(unsafe.Sizeof(hostMonitorInfo{}))}
	if hostCall(hostUser32, "GetMonitorInfoW", monitor, uintptr(unsafe.Pointer(&info))) == 0 {
		return v1.DesktopDisplay{}, false
	}
	dpiX, dpiY := uint32(96), uint32(96)
	if result, exists := hostOptionalCall(hostShcore, "GetDpiForMonitor", monitor, 0, uintptr(unsafe.Pointer(&dpiX)), uintptr(unsafe.Pointer(&dpiY))); !exists || result != 0 || dpiX == 0 {
		if strict {
			return v1.DesktopDisplay{}, false
		}
		dpiX = 96
	}
	if strict && dpiX != dpiY {
		return v1.DesktopDisplay{}, false
	}
	r := info.monitor
	return v1.DesktopDisplay{
		Name:        windows.UTF16ToString(info.device[:]),
		Primary:     info.flags&1 != 0,
		X:           int(r.left),
		Y:           int(r.top),
		Width:       int(r.right - r.left),
		Height:      int(r.bottom - r.top),
		DPI:         int(dpiX),
		ScaleFactor: float64(dpiX) / 96.0,
	}, true
}

func EnumDisplays() ([]v1.DesktopDisplay, error) {
	return windowsMonitors(false)
}

func windowsMonitors(strict bool) ([]v1.DesktopDisplay, error) {
	ensureHostDPI()
	hostDisplayEnumeration.Lock()
	defer hostDisplayEnumeration.Unlock()
	hostDisplayEnumeration.displays = nil
	hostDisplayEnumeration.strict = strict
	result := hostCall(hostUser32, "EnumDisplayMonitors", 0, 0, hostEnumDisplayCallback, 0)
	displays := hostDisplayEnumeration.displays
	hostDisplayEnumeration.displays = nil
	if result == 0 || len(displays) == 0 {
		return nil, hostWindowsError("EnumDisplayMonitors")
	}
	sort.Slice(displays, func(i, j int) bool {
		if displays[i].Primary != displays[j].Primary {
			return displays[i].Primary
		}
		if displays[i].X != displays[j].X {
			return displays[i].X < displays[j].X
		}
		return displays[i].Y < displays[j].Y
	})
	for i := range displays {
		displays[i].ID = fmt.Sprintf("display-%d", i+1)
	}
	return displays, nil
}
