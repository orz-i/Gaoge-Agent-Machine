package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

const ttyHelperEnv = "GAM_TEST_TTY_ARGS"

// TestWindowsTTYHelper is the child side of TestWindowsTTYConsole: it runs
// `gam tty` on the console of the pseudoconsole it was started in.
func TestWindowsTTYHelper(t *testing.T) {
	args := os.Getenv(ttyHelperEnv)
	if args == "" {
		t.Skip("helper process for TestWindowsTTYConsole")
	}
	in := windows.Handle(os.Stdin.Fd())
	var before, after uint32
	if err := windows.GetConsoleMode(in, &before); err != nil {
		fmt.Println("helper: stdin is not a console:", err)
		os.Exit(90)
	}
	err := run(context.Background(), strings.Split(args, "\x1f"), os.Stdin, os.Stdout, os.Stderr)
	if err := windows.GetConsoleMode(in, &after); err != nil {
		fmt.Println("helper: read restored console mode:", err)
		os.Exit(92)
	}
	fmt.Printf("restored:%t\r\n", before == after)
	var status exitStatus
	switch {
	case err == nil:
		os.Exit(0)
	case errors.As(err, &status):
		os.Exit(int(status))
	default:
		fmt.Println("helper:", err)
		os.Exit(91)
	}
}

// `gam tty` on a real console: raw input, VT output, resize polling, exit
// status and console mode restore, with a nested pseudoconsole.
func TestWindowsTTYConsole(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ws := t.TempDir()
	script := `while ($true) { $l = [Console]::ReadLine(); if ($l -eq 'q') { exit 5 }; 'size:{0}x{1}:{2}' -f [Console]::WindowHeight, [Console]::WindowWidth, $l }`
	t.Setenv(ttyHelperEnv, strings.Join([]string{"tty", "--workspace", ws, "--", "powershell.exe", "-NoLogo", "-NoProfile", "-Command", script}, "\x1f"))
	m, err := machine.OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeTestResource(t, m)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	term, err := m.StartTerminal(ctx, machine.Command{Args: []string{exe, "-test.run=^TestWindowsTTYHelper$"}}, machine.TerminalSize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTestResource(t, term)
	var mu sync.Mutex
	var out bytes.Buffer
	eof := make(chan struct{})
	go func() {
		defer close(eof)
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
	// Retype the line until the expected answer appears: the shell may not be
	// reading yet, and a resize is observed only on the next poll.
	expect := func(line, want string) {
		t.Helper()
		re := regexp.MustCompile(regexp.QuoteMeta(want))
		for ctx.Err() == nil {
			if _, err := term.Write([]byte(line + "\r")); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(time.Second)
			for time.Now().Before(deadline) {
				if re.MatchString(text()) {
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
		}
		t.Fatalf("never saw %q: %q", want, text())
	}
	expect("a", "size:24x80:a")
	if err = term.Resize(machine.TerminalSize{Rows: 30, Cols: 100}); err != nil {
		t.Fatal(err)
	}
	expect("b", "size:30x100:b")
	if _, err = term.Write([]byte("q\r")); err != nil {
		t.Fatal(err)
	}
	result, err := term.Wait(ctx)
	if err != nil || result.ExitCode != 5 {
		t.Fatalf("gam tty result: %+v %v; output %q", result, err, text())
	}
	select {
	case <-eof:
	case <-ctx.Done():
		t.Fatal("output did not reach EOF")
	}
	if !strings.Contains(text(), "restored:true") {
		t.Fatalf("console mode not restored: %q", text())
	}
}

func TestWindowsTerminalResizePolling(t *testing.T) {
	var w, h atomic.Int32
	w.Store(80)
	h.Store(24)
	calls := make(chan struct{}, 10)
	stop := pollTerminalResize(5*time.Millisecond, func() (int, int, error) { return int(w.Load()), int(h.Load()), nil }, func() { calls <- struct{}{} })
	select {
	case <-calls:
		t.Fatal("resize reported without a size change")
	case <-time.After(50 * time.Millisecond):
	}
	w.Store(100)
	select {
	case <-calls:
	case <-time.After(time.Second):
		t.Fatal("size change was not reported")
	}
	stop()
	h.Store(30)
	select {
	case <-calls:
		t.Fatal("resize reported after stop")
	case <-time.After(50 * time.Millisecond):
	}
}

func keyRecord(down bool, vk, char uint16) inputRecord {
	r := inputRecord{EventType: windows.KEY_EVENT}
	if down {
		binary.LittleEndian.PutUint32(r.Event[0:4], 1)
	}
	binary.LittleEndian.PutUint16(r.Event[6:8], vk)
	binary.LittleEndian.PutUint16(r.Event[10:12], char)
	return r
}

func TestWindowsConsoleInputRecords(t *testing.T) {
	for name, tc := range map[string]struct {
		rec  inputRecord
		want bool
	}{
		"char press":      {keyRecord(true, 'A', 'a'), true},
		"char release":    {keyRecord(false, 'A', 'a'), false},
		"arrow press":     {keyRecord(true, 0x26, 0), true},
		"shift press":     {keyRecord(true, 0x10, 0), false},
		"ctrl-c press":    {keyRecord(true, 'C', 3), true},
		"alt numpad done": {keyRecord(false, 0x12, 0xe9), true},
		"focus":           {inputRecord{EventType: windows.FOCUS_EVENT}, false},
		"window size":     {inputRecord{EventType: windows.WINDOW_BUFFER_SIZE_EVENT}, false},
	} {
		if got := producesInput(tc.rec); got != tc.want {
			t.Errorf("%s: got %t, want %t", name, got, tc.want)
		}
	}
}

func TestWindowsTerminalOutputRedirected(t *testing.T) {
	var buf bytes.Buffer
	out, restore, err := prepareTerminalOutput(&buf)
	if err != nil || out != &buf {
		t.Fatalf("redirected output wrapped or failed: %v", err)
	}
	if err := restore(); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(t.TempDir() + `\out`)
	if err != nil {
		t.Fatal(err)
	}
	defer closeTestResource(t, f)
	out, restore, err = prepareTerminalOutput(f)
	if err != nil || out != f {
		t.Fatalf("redirected output wrapped or failed: %v", err)
	}
	if err := restore(); err != nil {
		t.Fatal(err)
	}
}
