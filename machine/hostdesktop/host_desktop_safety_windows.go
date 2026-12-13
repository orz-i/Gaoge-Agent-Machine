//go:build windows

package hostdesktop

import (
	"runtime"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

type hostLastInputInfo struct{ size, tick uint32 }

func hostLastInputTick() uint32 {
	info := hostLastInputInfo{size: uint32(unsafe.Sizeof(hostLastInputInfo{}))}
	if hostCall(hostUser32, "GetLastInputInfo", uintptr(unsafe.Pointer(&info))) == 0 {
		return 0
	}
	return info.tick
}

func (d *HostDesktop) monitorHostOverride(driver *hostWindowsDriver) {
	ticker := time.NewTicker(120 * time.Millisecond)
	defer ticker.Stop()
	last := hostLastInputTick()
	pending := false
	for {
		select {
		case <-d.ctx.Done():
			return
		case <-ticker.C:
		}
		current := hostLastInputTick()
		if current != 0 && current != last {
			pending = true
		}
		if !d.isAgentActivelyControlling() {
			pending = false
		}
		if pending && driver.hostPhysicalOverride(current) {
			d.SetControlOwner("manual") //nolint:errcheck // The transfer is effective even if Windows refuses an input release; shutdown may also have begun.
			pending = false
		}
		last = current
	}
}

func (w *hostWindowsDriver) hostPhysicalOverride(tick uint32) bool {
	var position hostWinPoint
	if hostCall(hostUser32, "GetCursorPos", uintptr(unsafe.Pointer(&position))) == 0 {
		return true
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if tick == w.injectedTick {
		return false
	}
	if time.Since(w.injectedAt) > 250*time.Millisecond {
		return true
	}
	dx, dy := int64(position.x)-int64(w.injectedPos.x), int64(position.y)-int64(w.injectedPos.y)
	return dx*dx+dy*dy > 24*24
}

// MSG includes the native padding on the two supported 64-bit Windows ABIs.
type hostWinMessage struct {
	window  uintptr
	message uint32
	wparam  uintptr
	lparam  uintptr
	time    uint32
	point   hostWinPoint
	private uint32
}

type hostHotkeyReady struct {
	thread uint32
	err    error
}

func startHostEmergencyHotkey(d *HostDesktop) (func() error, error) {
	ready, done := make(chan hostHotkeyReady, 1), make(chan struct{})
	go runHostEmergencyHotkey(d, ready, done)
	result := <-ready
	if result.err != nil {
		<-done
		return nil, result.err
	}
	stop := sync.OnceValue(func() error {
		return stopHostEmergencyThread(result.thread, done)
	})
	return stop, nil
}

func stopHostEmergencyThread(thread uint32, done <-chan struct{}) error {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for {
		if hostCall(hostUser32, "PostThreadMessageW", uintptr(thread), 0x12, 0, 0) != 0 {
			<-done
			return nil
		}
		select {
		case <-done:
			return nil
		case <-timeout.C:
			return hostWindowsError("stop emergency hotkey thread")
		case <-ticker.C:
		}
	}
}

func runHostEmergencyHotkey(d *HostDesktop, ready chan<- hostHotkeyReady, done chan<- struct{}) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(done)
	var message hostWinMessage
	hostCall(hostUser32, "PeekMessageW", uintptr(unsafe.Pointer(&message)), 0, 0, 0, 0)
	const id = 0x4741
	const modifiers = 0x4007                                                     // CONTROL | ALT | SHIFT | NOREPEAT
	registered := hostCall(hostUser32, "RegisterHotKey", 0, id, modifiers, 0x13) // Pause
	if registered == 0 {
		registered = hostCall(hostUser32, "RegisterHotKey", 0, id, modifiers, 0x08) // Backspace
	}
	if registered == 0 {
		ready <- hostHotkeyReady{err: hostWindowsError("register emergency-stop hotkey")}
		return
	}
	defer hostCall(hostUser32, "UnregisterHotKey", 0, id)
	ready <- hostHotkeyReady{thread: windows.GetCurrentThreadId()}
	for {
		result := int32(hostCall(hostUser32, "GetMessageW", uintptr(unsafe.Pointer(&message)), 0, 0, 0))
		if result <= 0 {
			return
		}
		if message.message == 0x312 && message.wparam == id { // WM_HOTKEY
			d.SetControlOwner("manual") //nolint:errcheck // Ownership always transfers before input release; cancellation can race teardown.
		}
	}
}
