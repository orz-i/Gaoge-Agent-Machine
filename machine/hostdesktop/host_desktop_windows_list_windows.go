//go:build windows

package hostdesktop

import (
	"errors"
	"log"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

var hostWindowEnumeration struct {
	sync.Mutex
	displays []v1.DesktopDisplay
	active   uintptr
	windows  []v1.DesktopWindow
}

// Register the callback once: syscall callbacks cannot be freed on Windows.
var hostEnumWindowCallback = syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
	e := &hostWindowEnumeration
	if window, ok := readHostWindow(hwnd, e.active, e.displays); ok {
		e.windows = append(e.windows, window)
	}
	if len(e.windows) >= 40 {
		return 0
	}
	return 1
})

func ListVisibleWindows(displays []v1.DesktopDisplay) (active *v1.DesktopWindow, items []v1.DesktopWindow, err error) {
	if isDesktopLocked() {
		return nil, nil, ErrDesktopLocked
	}
	e := &hostWindowEnumeration
	e.Lock()
	defer e.Unlock()
	e.displays, e.active, e.windows = displays, hostCall(hostUser32, "GetForegroundWindow"), []v1.DesktopWindow{}
	result := hostCall(hostUser32, "EnumWindows", hostEnumWindowCallback, 0)
	items = e.windows
	e.windows, e.displays = nil, nil
	if result == 0 && len(items) < 40 {
		return nil, nil, hostWindowsError("EnumWindows")
	}
	for i := range items {
		if items[i].Active {
			window := items[i]
			active = &window
		}
	}
	return active, items, nil
}

func hostWindowClass(hwnd uintptr) string {
	var name [256]uint16
	hostCall(hostUser32, "GetClassNameW", hwnd, uintptr(unsafe.Pointer(&name[0])), uintptr(len(name)))
	return windows.UTF16ToString(name[:])
}

func hostWindowTitle(hwnd uintptr) string {
	var title [1024]uint16
	hostCall(hostUser32, "GetWindowTextW", hwnd, uintptr(unsafe.Pointer(&title[0])), uintptr(len(title)))
	runes := []rune(windows.UTF16ToString(title[:]))
	return string(runes[:min(len(runes), 200)])
}

func hostWindowExcluded(hwnd uintptr) bool {
	if hostCall(hostUser32, "IsWindowVisible", hwnd) == 0 || hostShellClass(hostWindowClass(hwnd)) {
		return true
	}
	var cloaked uint32
	result, exists := hostOptionalCall(hostDWM, "DwmGetWindowAttribute", hwnd, 14, uintptr(unsafe.Pointer(&cloaked)), unsafe.Sizeof(cloaked))
	if exists && result == 0 && cloaked != 0 {
		return true
	}
	return hostCall(hostUser32, "GetWindowLongW", hwnd, uintptr(uint32(0xffffffec)))&0x80 != 0 // GWL_EXSTYLE, WS_EX_TOOLWINDOW
}

func hostWindowBounds(hwnd uintptr) (v1.DesktopRect, bool) {
	var r hostWinRect
	result, exists := hostOptionalCall(hostDWM, "DwmGetWindowAttribute", hwnd, 9, uintptr(unsafe.Pointer(&r)), unsafe.Sizeof(r))
	if !exists || result != 0 {
		if hostCall(hostUser32, "GetWindowRect", hwnd, uintptr(unsafe.Pointer(&r))) == 0 {
			return v1.DesktopRect{}, false
		}
	}
	bounds := v1.DesktopRect{X: int(r.left), Y: int(r.top), Width: int(r.right - r.left), Height: int(r.bottom - r.top)}
	return bounds, bounds.Width > 1 && bounds.Height > 1
}

func readHostWindow(hwnd, foreground uintptr, displays []v1.DesktopDisplay) (v1.DesktopWindow, bool) {
	if hostWindowExcluded(hwnd) {
		return v1.DesktopWindow{}, false
	}
	title := hostWindowTitle(hwnd)
	if title == "" && hwnd != foreground {
		return v1.DesktopWindow{}, false
	}
	bounds, ok := hostWindowBounds(hwnd)
	if !ok {
		return v1.DesktopWindow{}, false
	}
	var pid uint32
	hostCall(hostUser32, "GetWindowThreadProcessId", hwnd, uintptr(unsafe.Pointer(&pid)))
	process, elevated := hostWindowProcess(pid)
	window := v1.DesktopWindow{ID: "0x" + strconv.FormatUint(uint64(hwnd), 16), Title: title, PID: int(pid), ProcessName: process, Elevated: elevated, Bounds: bounds, Active: hwnd == foreground, Minimized: hostCall(hostUser32, "IsIconic", hwnd) != 0}
	window.DisplayID = hostWindowDisplay(bounds, displays)
	return window, true
}

func hostWindowDisplay(bounds v1.DesktopRect, displays []v1.DesktopDisplay) string {
	x, y := bounds.X+bounds.Width/2, bounds.Y+bounds.Height/2
	for _, display := range displays {
		if x >= display.X && y >= display.Y && x < display.X+display.Width && y < display.Y+display.Height {
			return display.ID
		}
	}
	return ""
}

func hostWindowProcess(pid uint32) (string, bool) {
	process, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return "", false
	}
	defer hostCloseHandle(process)
	var name [1024]uint16
	size := uint32(len(name))
	var path string
	if windows.QueryFullProcessImageName(process, 0, &name[0], &size) == nil {
		path = filepath.Base(windows.UTF16ToString(name[:size]))
	}
	var token windows.Token
	if windows.OpenProcessToken(process, windows.TOKEN_QUERY, &token) != nil {
		return path, false
	}
	defer hostCloseHandle(windows.Handle(token))
	return path, token.IsElevated()
}

func hostCloseHandle(handle windows.Handle) {
	if err := windows.CloseHandle(handle); err != nil {
		// Invalid/closed handles are programming errors; preserve diagnostics.
		log.Printf("GAM desktop CloseHandle: %v", err)
	}
}

func FocusWindow(windowID, titleSubstring string) error {
	if isDesktopLocked() {
		return ErrDesktopLocked
	}
	displays, err := EnumDisplays()
	if err != nil {
		return err
	}
	_, items, err := ListVisibleWindows(displays)
	if err != nil {
		return err
	}
	hwnd := matchHostWindow(items, windowID, titleSubstring)
	if hwnd == 0 {
		return errors.New("desktop window was not found")
	}
	if hostCall(hostUser32, "IsIconic", hwnd) != 0 {
		hostCall(hostUser32, "ShowWindow", hwnd, 9) // SW_RESTORE
	}
	hostCall(hostUser32, "BringWindowToTop", hwnd)
	if hostCall(hostUser32, "SetForegroundWindow", hwnd) == 0 {
		return ErrDesktopInputBlocked
	}
	return nil
}

func matchHostWindow(items []v1.DesktopWindow, id, title string) uintptr {
	base := 10
	if strings.HasPrefix(strings.ToLower(id), "0x") {
		base = 0
	}
	wanted := parseHostWindowID(id, base)
	if wanted == 0 && id != "" {
		wanted = parseHostWindowID(id, 16)
	}
	title = strings.ToLower(strings.TrimSpace(title))
	for _, window := range items {
		hwnd := parseHostWindowID(window.ID, 0)
		if wanted != 0 && hwnd == wanted {
			return uintptr(hwnd)
		}
		if id == "" && title != "" && strings.Contains(strings.ToLower(window.Title+" "+window.ProcessName), title) {
			return uintptr(hwnd)
		}
	}
	return 0
}

func parseHostWindowID(id string, base int) uint64 {
	value, err := strconv.ParseUint(id, base, 64)
	if err != nil {
		return 0
	}
	return value
}
