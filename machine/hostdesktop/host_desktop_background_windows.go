//go:build windows

package hostdesktop

import (
	"context"
	"strings"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

type hostBackgroundTarget struct {
	hwnd           uintptr
	client, screen hostWinPoint
}

func (*hostWindowsAccessibility) performBackgroundAction(ctx context.Context, targetWindow uintptr, element *DesktopResolvedElement, action v1.DesktopAction, display v1.DesktopDisplay, fw, fh int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if isDesktopLocked() {
		return ErrDesktopLocked
	}
	target, err := hostResolveBackground(targetWindow, element, action, display, fw, fh)
	if err != nil {
		return err
	}
	if err := hostBackgroundPrivilege(target.hwnd); err != nil {
		return err
	}
	return hostBackgroundAction(ctx, target, action)
}

func hostResolveBackground(window uintptr, element *DesktopResolvedElement, action v1.DesktopAction, display v1.DesktopDisplay, fw, fh int) (hostBackgroundTarget, error) {
	if element != nil && element.NativeHandle != 0 {
		if err := hostBackgroundElementWindow(*element); err != nil {
			return hostBackgroundTarget{}, err
		}
		return hostBackgroundNative(element.NativeHandle, action, display, fw, fh)
	}
	hwnd, err := hostResolveBackgroundWindow(window, element, action)
	if err != nil {
		return hostBackgroundTarget{}, err
	}
	point, err := hostResolveBackgroundPoint(element, action, display, fw, fh)
	if err != nil {
		return hostBackgroundTarget{}, err
	}
	hwnd = hostBackgroundChild(hwnd, point)
	client := point
	if hostCall(hostUser32, "ScreenToClient", hwnd, uintptr(unsafe.Pointer(&client))) == 0 {
		return hostBackgroundTarget{}, ErrDesktopElementStale
	}
	return hostBackgroundTarget{hwnd: hwnd, client: client, screen: point}, nil
}

func hostResolveBackgroundWindow(window uintptr, element *DesktopResolvedElement, action v1.DesktopAction) (uintptr, error) {
	if element != nil {
		window = element.WindowHandle
	}
	if window == 0 {
		displays, err := EnumDisplays()
		if err != nil {
			return 0, err
		}
		active, items, err := ListVisibleWindows(displays)
		if err != nil {
			return 0, err
		}
		window = uiaTargetWindow(DesktopElementQuery{WindowID: action.WindowID, WindowTitle: action.WindowTitle}, active, items)
	}
	if window == 0 || hostCall(hostUser32, "IsWindow", window) == 0 {
		return 0, ErrDesktopElementStale
	}
	return window, nil
}

func hostResolveBackgroundPoint(element *DesktopResolvedElement, action v1.DesktopAction, display v1.DesktopDisplay, fw, fh int) (hostWinPoint, error) {
	if element != nil && action.X == 0 && action.Y == 0 && action.CoordSpace == "" {
		b := element.Element.Bounds
		return hostWinPoint{x: int32(b.X + b.Width/2), y: int32(b.Y + b.Height/2)}, nil
	}
	return hostBackgroundScreenPoint(action, display, fw, fh)
}

func hostBackgroundElementWindow(element DesktopResolvedElement) error {
	if element.WindowHandle == 0 || element.NativeHandle == element.WindowHandle {
		return nil
	}
	if hostCall(hostUser32, "IsChild", element.WindowHandle, element.NativeHandle) == 0 {
		return ErrDesktopElementStale
	}
	return nil
}

func hostBackgroundScreenPoint(action v1.DesktopAction, display v1.DesktopDisplay, fw, fh int) (hostWinPoint, error) {
	physX, physY, err := resolveDesktopPoint(action.X, action.Y, action.CoordSpace, fw, fh, display)
	if err != nil {
		return hostWinPoint{}, err
	}
	return hostWinPoint{x: int32(physX), y: int32(physY)}, nil
}

func hostBackgroundNative(hwnd uintptr, action v1.DesktopAction, display v1.DesktopDisplay, fw, fh int) (hostBackgroundTarget, error) {
	if hostCall(hostUser32, "IsWindow", hwnd) == 0 {
		return hostBackgroundTarget{}, ErrDesktopElementStale
	}
	var rect hostWinRect
	if hostCall(hostUser32, "GetClientRect", hwnd, uintptr(unsafe.Pointer(&rect))) == 0 {
		return hostBackgroundTarget{}, ErrDesktopElementStale
	}
	client := hostWinPoint{x: (rect.right - rect.left) / 2, y: (rect.bottom - rect.top) / 2}
	screen := client
	if hostCall(hostUser32, "ClientToScreen", hwnd, uintptr(unsafe.Pointer(&screen))) == 0 {
		return hostBackgroundTarget{}, ErrDesktopElementStale
	}
	if action.X != 0 || action.Y != 0 || action.CoordSpace != "" {
		var err error
		screen, err = hostBackgroundScreenPoint(action, display, fw, fh)
		if err != nil {
			return hostBackgroundTarget{}, err
		}
		client = screen
		if hostCall(hostUser32, "ScreenToClient", hwnd, uintptr(unsafe.Pointer(&client))) == 0 {
			return hostBackgroundTarget{}, ErrDesktopElementStale
		}
	}
	return hostBackgroundTarget{hwnd: hwnd, client: client, screen: screen}, nil
}

func hostBackgroundChild(parent uintptr, screen hostWinPoint) uintptr {
	for range 32 {
		client := screen
		if hostCall(hostUser32, "ScreenToClient", parent, uintptr(unsafe.Pointer(&client))) == 0 {
			break
		}
		// POINT is passed by value, packed in a single 64-bit argument on both
		// supported Windows ABIs. CWP_SKIPINVISIBLE | CWP_SKIPDISABLED.
		packed := uintptr(uint64(uint32(client.x)) | uint64(uint32(client.y))<<32)
		child := hostCall(hostUser32, "ChildWindowFromPointEx", parent, packed, 3)
		if child == 0 || child == parent {
			break
		}
		parent = child
	}
	return parent
}

func hostBackgroundPrivilege(hwnd uintptr) error {
	var pid uint32
	hostCall(hostUser32, "GetWindowThreadProcessId", hwnd, uintptr(unsafe.Pointer(&pid)))
	_, elevated := hostWindowProcess(pid)
	if elevated && !windows.GetCurrentProcessToken().IsElevated() {
		return ErrDesktopInputBlocked
	}
	return nil
}

func hostBackgroundAction(ctx context.Context, target hostBackgroundTarget, action v1.DesktopAction) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if isDesktopLocked() {
		return ErrDesktopLocked
	}
	switch action.Kind {
	case "invoke":
		if strings.EqualFold(hostWindowClass(target.hwnd), "Button") {
			return hostBackgroundSend(target.hwnd, 0x00f5, 0, 0)
		} // BM_CLICK
		fallthrough
	case "click", "double_click", "right_click":
		return hostBackgroundClick(ctx, target, action)
	case "scroll":
		return hostBackgroundScroll(ctx, target, action)
	case "type":
		for _, unit := range utf16.Encode([]rune(action.Text)) {
			if err := hostBackgroundPost(ctx, target.hwnd, 0x0102, uintptr(unit), 1); err != nil {
				return err
			} // WM_CHAR
		}
		return nil
	case "set_value":
		text, err := windows.UTF16FromString(action.Text)
		if err != nil {
			return err
		}
		return hostBackgroundSend(target.hwnd, 0x000c, 0, uintptr(unsafe.Pointer(&text[0]))) // WM_SETTEXT
	case "key", "press":
		return hostBackgroundKey(ctx, target.hwnd, action)
	default:
		return ErrDesktopActionUnsupported
	}
}

func hostBackgroundPost(ctx context.Context, hwnd uintptr, message uint32, wp, lp uintptr) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if isDesktopLocked() {
		return ErrDesktopLocked
	}
	if hostCall(hostUser32, "PostMessageW", hwnd, uintptr(message), wp, lp) == 0 {
		return ErrDesktopInputBlocked
	}
	return nil
}

//go:uintptrescapes
func hostBackgroundSend(hwnd uintptr, message uint32, wp, lp uintptr) error {
	var result uintptr
	if hostCall(hostUser32, "SendMessageTimeoutW", hwnd, uintptr(message), wp, lp, 2, 2000, uintptr(unsafe.Pointer(&result))) == 0 {
		return ErrDesktopInputBlocked
	} // SMTO_ABORTIFHUNG
	if message == 0x000c && result == 0 {
		return ErrDesktopActionUnsupported
	}
	return nil
}

func hostBackgroundPoint(point hostWinPoint) uintptr {
	return uintptr(uint32(uint16(point.x)) | uint32(uint16(point.y))<<16)
}

func hostBackgroundClick(ctx context.Context, target hostBackgroundTarget, action v1.DesktopAction) error {
	down, up, held := uint32(0x0201), uint32(0x0202), uintptr(1)
	if action.Kind == "right_click" || action.Button == "right" {
		down, up, held = 0x0204, 0x0205, 2
	}
	if action.Button != "" && action.Button != "left" && action.Button != "right" {
		return ErrDesktopActionUnsupported
	}
	messages := []uint32{down, up}
	if action.Kind == "double_click" {
		double := uint32(0x0203)
		if held == 2 {
			double = 0x0206
		}
		messages = append(messages, double, up)
	}
	for _, message := range messages {
		wp := held
		if message == up {
			wp = 0
		}
		if err := hostBackgroundPost(ctx, target.hwnd, message, wp, hostBackgroundPoint(target.client)); err != nil {
			return err
		}
	}
	return nil
}

func hostBackgroundScroll(ctx context.Context, target hostBackgroundTarget, action v1.DesktopAction) error {
	dx, dy := desktopScrollDeltas(action)
	for _, wheel := range []struct {
		message uint32
		delta   int
	}{{0x020a, -dy}, {0x020e, dx}} {
		if wheel.delta != 0 {
			wp := uintptr(uint32(uint16(int16(clampHostInt(wheel.delta, -32768, 32767)))) << 16)
			if err := hostBackgroundPost(ctx, target.hwnd, wheel.message, wp, hostBackgroundPoint(target.screen)); err != nil {
				return err
			}
		}
	}
	return nil
}

func hostBackgroundKey(ctx context.Context, hwnd uintptr, action v1.DesktopAction) error {
	keys, err := hostActionKeys(action)
	if err != nil {
		return err
	}
	if err := checkHostHotkey(keys, hostWindowClass(hwnd)); err != nil {
		return err
	}
	// Posted modifier messages do not update GetKeyState. Reject chords rather
	// than silently sending a different key or touching global keyboard state.
	if len(keys) != 1 || len(action.Modifiers) != 0 {
		return ErrDesktopActionUnsupported
	}
	key := keys[0]
	scan := uint32(hostCall(hostUser32, "MapVirtualKeyW", uintptr(key), 0)) & 0xff
	lp := uint32(1) | scan<<16
	if hostExtendedKey(key) {
		lp |= 1 << 24
	}
	if err := hostBackgroundPost(ctx, hwnd, 0x0100, uintptr(key), uintptr(lp)); err != nil {
		return err
	}
	return hostBackgroundPost(ctx, hwnd, 0x0101, uintptr(key), uintptr(lp|0xc0000000))
}
