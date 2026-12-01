package integration

import (
	"bytes"
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

// TestWindowsTTYKeys drives the real gam.exe tty from a pseudoconsole, as an
// operator's console would: the bytes written are what Windows Terminal or
// conhost send for each key in VT input mode. It stands in for typing into an
// interactive console, which an automated run cannot do.
func TestWindowsTTYKeys(t *testing.T) {
	binary := os.Getenv("GAM_SERVER_BINARY")
	if binary == "" {
		t.Skip("set GAM_SERVER_BINARY to drive the real gam tty")
	}
	host, err := machine.OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	script := `try { while ($true) { $l = [Console]::ReadLine(); if ($l -eq 'q') { exit 5 }; ` +
		`'line:{0}:{1}x{2}' -f $l, [Console]::WindowHeight, [Console]::WindowWidth } } finally { [Console]::Write('finally') }`
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	start := func() (*machine.Terminal, func() string) {
		t.Helper()
		term, err := host.StartTerminal(ctx, machine.Command{Args: []string{binary, "tty", "--workspace", t.TempDir(), "--",
			"powershell.exe", "-NoLogo", "-NoProfile", "-Command", script}}, machine.TerminalSize{Rows: 24, Cols: 80})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { term.Close() })
		var mu sync.Mutex
		var out bytes.Buffer
		go func() {
			b := make([]byte, 4096)
			for {
				n, err := term.Read(b)
				mu.Lock()
				out.Write(b[:n])
				mu.Unlock()
				if err != nil {
					return
				}
			}
		}()
		return term, func() string { mu.Lock(); defer mu.Unlock(); return terminalText("windows", out.String()) }
	}
	await := func(text func() string, want string) {
		t.Helper()
		for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if strings.Contains(text(), want) {
				return
			}
		}
		t.Fatalf("never saw %q: %q", want, text())
	}
	send := func(term *machine.Terminal, keys string) {
		t.Helper()
		if _, err := term.Write([]byte(keys)); err != nil {
			t.Fatal(err)
		}
	}

	term, text := start()
	// Wait until the inner shell reads lines before typing edited input.
	for !strings.Contains(text(), "line:ready:") {
		send(term, "ready\r")
		time.Sleep(500 * time.Millisecond)
		if ctx.Err() != nil {
			t.Fatalf("shell not reading: %q", text())
		}
	}
	send(term, "abX\x7fc\r") // Backspace (DEL) erases X.
	await(text, "line:abc:24x80")
	send(term, "ac\x1b[Db\r") // Left arrow moves before c.
	await(text, "line:abc:24x80")
	send(term, "xy\x1b[H>\x1b[F<\r") // Home and End.
	await(text, "line:>xy<:24x80")
	if err = term.Resize(machine.TerminalSize{Rows: 30, Cols: 100}); err != nil {
		t.Fatal(err)
	}
	// The resize is observed on gam tty's next size poll.
	for deadline := time.Now().Add(15 * time.Second); !strings.Contains(text(), "line:r:30x100"); time.Sleep(300 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("resize not forwarded: %q", text())
		}
		send(term, "r\r")
	}
	send(term, "q\r")
	r, err := term.Wait(ctx)
	if err != nil || r.ExitCode != 5 {
		t.Fatalf("gam tty exit: %+v %v; output %q", r, err, text())
	}

	// Ctrl+C reaches the remote program as an interrupt; gam tty itself keeps
	// the console raw and reports the program's own exit.
	term, text = start()
	for !strings.Contains(text(), "line:ready:") {
		send(term, "ready\r")
		time.Sleep(500 * time.Millisecond)
		if ctx.Err() != nil {
			t.Fatalf("shell not reading: %q", text())
		}
	}
	send(term, "\x03")
	await(text, "finally")
	r, err = term.Wait(ctx)
	if err != nil || r.Cancelled {
		t.Fatalf("gam tty after Ctrl+C: %+v %v; output %q", r, err, text())
	}
	t.Logf("Ctrl+C: inner program interrupted, gam tty exit code %d", r.ExitCode)
}
