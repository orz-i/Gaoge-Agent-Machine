//go:build darwin

package hostdesktop

import (
	"context"
	"errors"
	"slices"
	"strings"
	"unicode/utf16"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

const (
	darwinKeyDown      = 10
	darwinKeyUp        = 11
	darwinFlagsChanged = 12

	darwinKeyQ          = 0x0c
	darwinBackspace     = 0x33 // kVK_Delete, the Mac keyboard's ⌫ key
	darwinEscape        = 0x35
	darwinCommand       = 0x37
	darwinShift         = 0x38
	darwinOption        = 0x3a
	darwinControl       = 0x3b
	darwinForwardDelete = 0x75
	darwinEnd           = 0x77

	darwinShiftFlag      = 1 << 17
	darwinControlFlag    = 1 << 18
	darwinOptionFlag     = 1 << 19
	darwinCommandFlag    = 1 << 20
	darwinEmergencyFlags = darwinShiftFlag | darwinControlFlag | darwinOptionFlag
	darwinModifiers      = darwinEmergencyFlags | darwinCommandFlag
)

// HIToolbox/Events.h virtual positions. Text entry is layout independent.
var darwinKeys = map[string]uint16{
	"a": 0x00, "s": 0x01, "d": 0x02, "f": 0x03, "h": 0x04, "g": 0x05,
	"z": 0x06, "x": 0x07, "c": 0x08, "v": 0x09, "b": 0x0b, "q": darwinKeyQ,
	"w": 0x0d, "e": 0x0e, "r": 0x0f, "y": 0x10, "t": 0x11,
	"1": 0x12, "2": 0x13, "3": 0x14, "4": 0x15, "6": 0x16, "5": 0x17,
	"=": 0x18, "9": 0x19, "7": 0x1a, "-": 0x1b, "8": 0x1c, "0": 0x1d,
	"]": 0x1e, "o": 0x1f, "u": 0x20, "[": 0x21, "i": 0x22, "p": 0x23,
	"l": 0x25, "j": 0x26, "'": 0x27, "k": 0x28, ";": 0x29, "\\": 0x2a,
	",": 0x2b, "/": 0x2c, "n": 0x2d, "m": 0x2e, ".": 0x2f, "`": 0x32,
	"enter": 0x24, "return": 0x24, "tab": 0x30, "space": 0x31, " ": 0x31,
	"escape": darwinEscape, "esc": darwinEscape, "backspace": darwinBackspace,
	"delete": darwinForwardDelete, "del": darwinForwardDelete, "insert": 0x72,
	"arrowleft": 0x7b, "arrowright": 0x7c, "arrowdown": 0x7d, "arrowup": 0x7e,
	"left": 0x7b, "right": 0x7c, "down": 0x7d, "up": 0x7e,
	"home": 0x73, "end": darwinEnd, "pageup": 0x74, "pagedown": 0x79,
	"control": darwinControl, "ctrl": darwinControl, "shift": darwinShift,
	"alt": darwinOption, "option": darwinOption,
	"command": darwinCommand, "cmd": darwinCommand, "meta": darwinCommand, "os": darwinCommand, "win": darwinCommand,
	"f1": 0x7a, "f2": 0x78, "f3": 0x63, "f4": 0x76, "f5": 0x60, "f6": 0x61,
	"f7": 0x62, "f8": 0x64, "f9": 0x65, "f10": 0x6d, "f11": 0x67, "f12": 0x6f,
}

var darwinModifierKeys = [...]uint16{darwinCommand, darwinControl, darwinOption, darwinShift}

func darwinKeyModifier(key uint16) uint64 {
	switch key {
	case darwinControl:
		return darwinControlFlag
	case darwinShift:
		return darwinShiftFlag
	case darwinOption:
		return darwinOptionFlag
	case darwinCommand:
		return darwinCommandFlag
	}
	return 0
}

func (i *darwinInput) heldFlags() uint64 {
	var flags uint64
	for _, key := range darwinModifierKeys {
		if i.keys[key] {
			flags |= darwinKeyModifier(key)
		}
	}
	return flags
}

func darwinActionKeys(modifiers, names []string) ([]uint16, error) {
	if len(modifiers)+len(names) > 16 {
		return nil, errors.New("desktop chord exceeds 16 keys")
	}
	var keys, ordinary []uint16
	for j, name := range slices.Concat(modifiers, names) {
		key, ok := darwinKeys[strings.ToLower(name)]
		if !ok {
			return nil, errors.New("unsupported desktop key")
		}
		if darwinKeyModifier(key) != 0 {
			if !slices.Contains(keys, key) {
				keys = append(keys, key)
			}
		} else if j < len(modifiers) {
			return nil, errors.New("unsupported desktop modifier")
		} else if !slices.Contains(ordinary, key) {
			ordinary = append(ordinary, key)
		}
	}
	// Press modifiers before non-modifiers, including for reversed hotkeys.
	return append(keys, ordinary...), nil
}

// Include all held keys, even if the caller sends Q first and adds Command
// and Control in later messages. Mouse modifiers cross the same check.
func (i *darwinInput) checkChord(keys []uint16) error {
	pressed := i.keys
	flags := i.heldFlags() | i.output.modifiers()
	for _, key := range keys {
		pressed[key] = true
		flags |= darwinKeyModifier(key)
	}
	if flags&darwinCommandFlag != 0 {
		if pressed[darwinKeyQ] && flags&(darwinControlFlag|darwinShiftFlag) != 0 {
			return ErrDesktopHotkeyBlocked // Lock screen or log out, including immediate logout.
		}
		if pressed[darwinEscape] && flags&darwinOptionFlag != 0 {
			return ErrDesktopHotkeyBlocked // Force Quit
		}
	}
	const ctrlOption = darwinControlFlag | darwinOptionFlag
	if flags&ctrlOption == ctrlOption && (pressed[darwinForwardDelete] || pressed[darwinEnd]) {
		return ErrDesktopHotkeyBlocked
	}
	if pressed[darwinBackspace] && flags&darwinEmergencyFlags == darwinEmergencyFlags {
		return ErrDesktopHotkeyBlocked
	}
	return nil
}

func (i *darwinInput) postKey(ctx context.Context, key uint16, down bool) error {
	flags := i.heldFlags()
	e := darwinInputEvent{kind: darwinKeyUp, key: key, flags: flags &^ darwinKeyModifier(key)}
	if down {
		e.kind = darwinKeyDown
		e.flags = flags | darwinKeyModifier(key)
	}
	return i.post(ctx, e)
}

func (i *darwinInput) pressKeys(ctx context.Context, keys []uint16) ([]uint16, error) {
	if err := i.checkChord(keys); err != nil {
		return nil, err
	}
	var added []uint16
	for _, key := range keys {
		if !i.keys[key] {
			if err := i.postKey(ctx, key, true); err != nil {
				return nil, err
			}
			added = append(added, key)
		}
	}
	return added, nil
}

func (i *darwinInput) releaseKeys(ctx context.Context, keys []uint16) error {
	for j := len(keys) - 1; j >= 0; j-- {
		if key := keys[j]; i.keys[key] {
			if err := i.postKey(ctx, key, false); err != nil {
				return err
			}
		}
	}
	return nil
}

func (i *darwinInput) keyboardAction(ctx context.Context, a v1.DesktopAction) error {
	names := []string{a.Key}
	if a.Kind == "hotkey" {
		names = a.Keys
	}
	keys, err := darwinActionKeys(a.Modifiers, names)
	if err != nil {
		return err
	}
	if len(keys) == 0 {
		return errors.New("desktop key or chord is required")
	}
	if a.Kind == "up" {
		return i.releaseKeys(ctx, keys)
	}
	added, err := i.pressKeys(ctx, keys)
	if err != nil || a.Kind == "down" {
		return err
	}
	return i.releaseKeys(ctx, added)
}

// Keep each Quartz Unicode string small and never split a surrogate pair.
// A fenced batch carries at most eight strings, even for a 16 KiB paste.
func (i *darwinInput) typeText(ctx context.Context, text string, batch darwinInputBatches) error {
	const chunk = 16
	units := utf16.Encode([]rune(text))
	for len(units) > 0 {
		err := batch(func() error {
			// Keycode zero carries the Unicode override. Do not release a held
			// ANSI A, or let a shortcut modifier reinterpret literal text.
			if i.keys[0] || (i.heldFlags()|i.output.modifiers())&(darwinModifiers&^darwinShiftFlag) != 0 {
				return ErrDesktopHotkeyBlocked
			}
			for j := 0; j < 8 && len(units) != 0; j++ {
				n := min(len(units), chunk)
				if n < len(units) && units[n] >= 0xdc00 && units[n] <= 0xdfff {
					n--
				}
				for _, kind := range [...]uint32{darwinKeyDown, darwinKeyUp} {
					if err := i.post(ctx, darwinInputEvent{kind: kind, text: units[:n]}); err != nil {
						return err
					}
				}
				units = units[n:]
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}
