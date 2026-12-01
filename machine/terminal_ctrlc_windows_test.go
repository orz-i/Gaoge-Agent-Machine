package machine

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// A terminal program receives the Ctrl+C typed into its pseudoconsole even
// when GAM itself ignores Ctrl+C, as it does when started with
// CREATE_NEW_PROCESS_GROUP; the ignore state of GAM is kept.
func TestWindowsTerminalCtrlCWhileIgnored(t *testing.T) {
	ignored := ignoresCtrlC()
	t.Cleanup(func() {
		flag := uintptr(0)
		if ignored {
			flag = 1
		}
		procSetConsoleCtrlHandler.Call(0, flag)
	})
	if r, _, err := procSetConsoleCtrlHandler.Call(0, 1); r == 0 {
		t.Fatal(err)
	}
	if !ignoresCtrlC() {
		t.Fatal("ConsoleFlags does not report the ignored Ctrl+C state")
	}
	m, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	term, err := m.StartTerminal(ctx, Command{Args: []string{"ping.exe", "-n", "60", "127.0.0.1"}}, TerminalSize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	defer term.Close()
	if !ignoresCtrlC() {
		t.Fatal("starting a terminal changed the Ctrl+C state of this process")
	}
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
	text := func() string { mu.Lock(); defer mu.Unlock(); return out.String() }
	for deadline := time.Now().Add(15 * time.Second); strings.Count(text(), "127.0.0.1") < 3; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("ping not running: %q", text())
		}
	}
	if _, err = term.Write([]byte("\x03")); err != nil {
		t.Fatal(err)
	}
	interrupted := time.Now()
	r, err := term.Wait(ctx)
	if err != nil || r.Cancelled || time.Since(interrupted) > 10*time.Second {
		t.Fatalf("Ctrl+C did not stop ping: %+v %v after %v", r, err, time.Since(interrupted))
	}
}
