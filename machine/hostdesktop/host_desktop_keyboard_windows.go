//go:build windows

package hostdesktop

import (
	"errors"
	"unicode/utf16"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func (w *hostWindowsDriver) hostKeyboardAction(action v1.DesktopAction) error {
	if action.Kind == "type" || action.Kind == "char" || action.Kind == "paste" {
		return w.sendHostInputs(hostUnicodeEvents(action.Text))
	}
	keys, err := hostActionKeys(action)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if isDesktopLocked() {
		return ErrDesktopLocked
	}
	effective := append([]uint16{}, keys...)
	for held := range w.held {
		effective = append(effective, held.key)
	}
	for _, modifier := range []uint16{0x11, 0x12, 0x10, 0x5b, 0x5c} {
		if hostCall(hostUser32, "GetAsyncKeyState", uintptr(modifier))&0x8000 != 0 {
			effective = append(effective, modifier)
		}
	}
	if action.Kind != "up" {
		if err := checkHostHotkey(effective, hostWindowClass(hostCall(hostUser32, "GetForegroundWindow"))); err != nil {
			return err
		}
	}
	return w.sendHostInputsLocked(w.hostChordEvents(keys, action.Kind))
}

func hostModifierKeys(names []string) ([]uint16, error) {
	keys := make([]uint16, 0, len(names))
	for _, name := range names {
		key, ok := hostVirtualKey(name)
		if !ok || (key != 0x10 && key != 0x11 && key != 0x12 && key != 0x5b) {
			return nil, errors.New("unsupported desktop modifier")
		}
		keys = append(keys, key)
	}
	return keys, nil
}

func (w *hostWindowsDriver) hostModifierEvents(keys []uint16) (down, up []hostInputEvent) {
	for _, key := range keys {
		event := hostMappedKeyEvent(key, false)
		if _, held := w.held[event.held]; !held {
			down = append(down, event)
			up = append([]hostInputEvent{hostMappedKeyEvent(key, true)}, up...)
		}
	}
	return down, up
}

func hostUnicodeEvents(text string) []hostInputEvent {
	units := utf16.Encode([]rune(text))
	events := make([]hostInputEvent, 0, len(units)*2)
	for _, unit := range units {
		events = append(events, hostKeyEvent(0, unit, 4), hostKeyEvent(0, unit, 6))
	}
	return events
}

func hostActionKeys(action v1.DesktopAction) ([]uint16, error) {
	names := append([]string{}, action.Modifiers...)
	if action.Kind == "hotkey" {
		names = append(names, action.Keys...)
	} else {
		names = append(names, action.Key)
	}
	if len(names) == 0 || len(names) > 16 {
		return nil, errors.New("desktop key or chord is required (maximum 16 keys)")
	}
	keys := make([]uint16, 0, len(names))
	seen := make(map[uint16]bool)
	for _, name := range names {
		key, ok := hostVirtualKey(name)
		if !ok {
			return nil, errors.New("unsupported desktop key")
		}
		if !seen[key] {
			keys = append(keys, key)
			seen[key] = true
		}
	}
	return keys, nil
}

func hostMappedKeyEvent(key uint16, up bool) hostInputEvent {
	scan := uint16(hostCall(hostUser32, "MapVirtualKeyW", uintptr(key), 0))
	flags := uint32(0)
	if up {
		flags |= 2
	}
	if hostExtendedKey(key) {
		flags |= 1
	}
	return hostKeyEvent(key, scan, flags)
}

func hostExtendedKey(key uint16) bool {
	return key >= 0x21 && key <= 0x2e || key == 0x5b || key == 0x5c
}

func (w *hostWindowsDriver) hostChordEvents(keys []uint16, kind string) []hostInputEvent {
	var events, release []hostInputEvent
	for _, key := range keys {
		event := hostMappedKeyEvent(key, kind == "up")
		if kind == "up" {
			if _, held := w.held[event.held]; held {
				events = append(events, event)
			}
			continue
		}
		if _, held := w.held[event.held]; !held {
			events = append(events, event)
			release = append(release, hostMappedKeyEvent(key, true))
		}
	}
	if kind != "down" && kind != "up" {
		for i := len(release) - 1; i >= 0; i-- {
			events = append(events, release[i])
		}
	}
	return events
}
