package hostdesktop

import "strings"

var hostVirtualKeys = map[string]uint16{
	"enter": 0x0d, "return": 0x0d, "tab": 0x09, "escape": 0x1b, "esc": 0x1b,
	"backspace": 0x08, "delete": 0x2e, "del": 0x2e, "insert": 0x2d,
	"arrowup": 0x26, "arrowdown": 0x28, "arrowleft": 0x25, "arrowright": 0x27,
	"up": 0x26, "down": 0x28, "left": 0x25, "right": 0x27,
	"home": 0x24, "end": 0x23, "pageup": 0x21, "pagedown": 0x22,
	"space": 0x20, " ": 0x20, "control": 0x11, "ctrl": 0x11, "alt": 0x12,
	"shift": 0x10, "meta": 0x5b, "win": 0x5b, "os": 0x5b,
	"f1": 0x70, "f2": 0x71, "f3": 0x72, "f4": 0x73, "f5": 0x74, "f6": 0x75,
	"f7": 0x76, "f8": 0x77, "f9": 0x78, "f10": 0x79, "f11": 0x7a, "f12": 0x7b,
}

func hostVirtualKey(name string) (uint16, bool) {
	name = strings.ToLower(name)
	if value, ok := hostVirtualKeys[name]; ok {
		return value, true
	}
	if len(name) == 1 && (name[0] >= 'a' && name[0] <= 'z') {
		return uint16(name[0] - 'a' + 'A'), true
	}
	if len(name) == 1 && name[0] >= '0' && name[0] <= '9' {
		return uint16(name[0]), true
	}
	return 0, false
}

func hostShellClass(class string) bool {
	switch class {
	case "Progman", "WorkerW", "Shell_TrayWnd", "Shell_SecondaryTrayWnd":
		return true
	default:
		return false
	}
}

// Called on the entire effective chord, including previously held modifiers.
func checkHostHotkey(keys []uint16, foregroundClass string) error {
	set := make(map[uint16]bool, len(keys))
	for _, key := range keys {
		set[key] = true
	}
	if set[0x11] && set[0x12] && (set[0x2e] || set[0x23]) {
		return ErrDesktopHotkeyBlocked
	}
	if (set[0x5b] || set[0x5c]) && set['L'] {
		return ErrDesktopHotkeyBlocked
	}
	if set[0x12] && set[0x73] && hostShellClass(foregroundClass) {
		return ErrDesktopHotkeyBlocked
	}
	return nil
}
