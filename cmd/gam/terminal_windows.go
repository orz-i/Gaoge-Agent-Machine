package main

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/term"
)

// GAM-18: the `gam tty` console on Windows. There is no SIGWINCH, so the
// console window size is polled; there is no poll(2) on console input, so the
// input handle is waited on with a timeout and only read when it holds
// records that produce characters.

var (
	ttyKernel32           = windows.NewLazySystemDLL("kernel32.dll")
	procPeekConsoleInputW = ttyKernel32.NewProc("PeekConsoleInputW")
	procReadConsoleInputW = ttyKernel32.NewProc("ReadConsoleInputW")
	procPeekNamedPipe     = ttyKernel32.NewProc("PeekNamedPipe")
)

const (
	terminalInputWait  = 50 * time.Millisecond
	terminalResizePoll = 100 * time.Millisecond
)

// terminalWindowSize reports the console window size. Windows reports it
// for the console output buffer, not the input handle fd, so it queries
// stdout and falls back to CONOUT$ when stdout is redirected.
func terminalWindowSize(fd int) (width, height int, err error) {
	if out, err := windows.GetStdHandle(windows.STD_OUTPUT_HANDLE); err == nil {
		if w, h, err := term.GetSize(int(out)); err == nil {
			return w, h, nil
		}
	}
	name, err := windows.UTF16PtrFromString("CONOUT$")
	if err != nil {
		return 0, 0, err
	}
	out, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return 0, 0, fmt.Errorf("open console output: %w", err)
	}
	defer windows.CloseHandle(out)
	return term.GetSize(int(out))
}

// prepareTerminalOutput enables VT processing on a console stdout so the
// pseudoconsole's escape sequences are rendered. Redirected output is left
// alone. The returned function restores the original mode.
func prepareTerminalOutput(stdout io.Writer) (restore func(), err error) {
	f, ok := stdout.(*os.File)
	if !ok {
		return func() {}, nil
	}
	h := windows.Handle(f.Fd())
	var mode uint32
	if windows.GetConsoleMode(h, &mode) != nil {
		return func() {}, nil
	}
	vt := mode | windows.ENABLE_PROCESSED_OUTPUT | windows.ENABLE_VIRTUAL_TERMINAL_PROCESSING
	// The pseudoconsole emits explicit CR LF; older consoles reject this flag.
	if windows.SetConsoleMode(h, vt|windows.DISABLE_NEWLINE_AUTO_RETURN) != nil {
		if err := windows.SetConsoleMode(h, vt); err != nil {
			return nil, fmt.Errorf("enable virtual terminal output: %w", err)
		}
	}
	return func() { _ = windows.SetConsoleMode(h, mode) }, nil
}

// notifyTerminalResize polls the console window size and calls resize when
// it changes, until stop is called. stop waits for the poller to exit.
func notifyTerminalResize(resize func()) (stop func()) {
	return pollTerminalResize(terminalResizePoll, func() (int, int, error) { return terminalWindowSize(-1) }, resize)
}

func pollTerminalResize(interval time.Duration, size func() (int, int, error), resize func()) (stop func()) {
	finished := make(chan struct{})
	exited := make(chan struct{})
	lastW, lastH, _ := size()
	go func() {
		defer close(exited)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-finished:
				return
			case <-ticker.C:
				w, h, err := size()
				if err != nil || (w == lastW && h == lastH) {
					continue
				}
				lastW, lastH = w, h
				resize()
			}
		}
	}()
	return func() {
		close(finished)
		<-exited
	}
}

// The CLI exclusively owns stdin while in raw mode. Waiting with a timeout
// lets an idle console wake on cancellation without closing it, and a read
// is issued only when it cannot block, so no keystroke is consumed after
// cancellation. Pipes (used by tests) are polled with PeekNamedPipe.
func pumpTerminalInput(ctx context.Context, input *os.File, dst io.Writer) {
	h := windows.Handle(input.Fd())
	var mode uint32
	if windows.GetConsoleMode(h, &mode) == nil {
		pumpConsoleInput(ctx, h, dst)
		return
	}
	if t, err := windows.GetFileType(h); err != nil || t != windows.FILE_TYPE_PIPE {
		// Disk files never block; copy until EOF or cancellation.
		pumpReader(ctx, input, func() (bool, error) { return true, nil }, dst)
		return
	}
	pumpReader(ctx, input, func() (bool, error) { return pipeInputReady(h) }, dst)
}

func pumpReader(ctx context.Context, input io.Reader, ready func() (bool, error), dst io.Writer) {
	buf := make([]byte, 4096)
	for ctx.Err() == nil {
		ok, err := ready()
		if err != nil {
			return
		}
		if !ok {
			continue
		}
		n, err := input.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func pipeInputReady(h windows.Handle) (bool, error) {
	var avail uint32
	r, _, err := procPeekNamedPipe.Call(uintptr(h), 0, 0, 0, uintptr(unsafe.Pointer(&avail)), 0)
	if r == 0 {
		return false, err
	}
	if avail == 0 {
		time.Sleep(terminalInputWait)
		return false, nil
	}
	return true, nil
}

// inputRecord mirrors INPUT_RECORD: a WORD event type and a 16-byte union.
type inputRecord struct {
	EventType uint16
	_         uint16
	Event     [16]byte
}

func pumpConsoleInput(ctx context.Context, h windows.Handle, dst io.Writer) {
	units := make([]uint16, 1024)
	var high uint16 // a high surrogate split across reads
	for ctx.Err() == nil {
		ok, err := consoleInputReady(h)
		if err != nil {
			return
		}
		if !ok {
			continue
		}
		// ReadConsoleW returns VT sequences in VT input mode. Unlike
		// os.File.Read it does not treat Ctrl-Z as end of input.
		start := 0
		if high != 0 {
			units[0], start, high = high, 1, 0
		}
		var n uint32
		if err := windows.ReadConsole(h, &units[start], uint32(len(units)-start), &n, nil); err != nil {
			return
		}
		got := units[:start+int(n)]
		if len(got) > 0 && utf16.IsSurrogate(rune(got[len(got)-1])) && got[len(got)-1] < 0xdc00 {
			high = got[len(got)-1]
			got = got[:len(got)-1]
		}
		if len(got) == 0 {
			continue
		}
		if _, err := dst.Write([]byte(string(utf16.Decode(got)))); err != nil {
			return
		}
	}
}

// consoleInputReady waits briefly for console input and reports whether a
// read would return characters. Records that produce none (focus, mouse,
// window size, key release, bare modifiers) are discarded so they do not keep
// the handle signaled.
func consoleInputReady(h windows.Handle) (bool, error) {
	ev, err := windows.WaitForSingleObject(h, uint32(terminalInputWait/time.Millisecond))
	if err != nil {
		return false, err
	}
	if ev != windows.WAIT_OBJECT_0 {
		return false, nil
	}
	var records [64]inputRecord
	var n uint32
	if r, _, err := procPeekConsoleInputW.Call(uintptr(h), uintptr(unsafe.Pointer(&records[0])), uintptr(len(records)), uintptr(unsafe.Pointer(&n))); r == 0 {
		return false, err
	}
	for _, rec := range records[:n] {
		if producesInput(rec) {
			return true, nil
		}
	}
	if n > 0 {
		var discarded uint32
		if r, _, err := procReadConsoleInputW.Call(uintptr(h), uintptr(unsafe.Pointer(&records[0])), uintptr(n), uintptr(unsafe.Pointer(&discarded))); r == 0 {
			return false, err
		}
	}
	return false, nil
}

// producesInput reports whether a KEY_EVENT record yields characters or a
// VT sequence: a key press other than a bare modifier, or the Alt release
// that completes Alt+numpad input. Ordinary key releases yield nothing.
func producesInput(rec inputRecord) bool {
	if rec.EventType != windows.KEY_EVENT {
		return false
	}
	keyDown := binary.LittleEndian.Uint32(rec.Event[0:4]) != 0
	vk := binary.LittleEndian.Uint16(rec.Event[6:8])
	char := binary.LittleEndian.Uint16(rec.Event[10:12])
	if !keyDown {
		return vk == 0x12 && char != 0
	}
	if char != 0 {
		return true
	}
	switch vk {
	case 0x10, 0x11, 0x12, 0x14, 0x5b, 0x5c, 0x90, 0x91, 0xa0, 0xa1, 0xa2, 0xa3, 0xa4, 0xa5:
		// Shift, Ctrl, Alt, Caps Lock, Windows keys, Num Lock, Scroll Lock
		// and their left/right variants.
		return false
	}
	return true
}
