package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

func TestWin32InputModeFilter(t *testing.T) {
	in := "a\x1b[?9001h\x1b[?1004hb\x1b[?9001lc\x1b[?900d\x1b"
	want := "a\x1b[?1004hbc\x1b[?900d\x1b"
	// Every split point, including inside a request.
	for i := 0; i <= len(in); i++ {
		var buf bytes.Buffer
		f := &win32InputModeFilter{w: &buf}
		for _, part := range []string{in[:i], in[i:]} {
			if n, err := f.Write([]byte(part)); err != nil || n != len(part) {
				t.Fatalf("split %d: write %d, %v", i, n, err)
			}
		}
		if err := f.Flush(); err != nil {
			t.Fatal(err)
		}
		if buf.String() != want {
			t.Fatalf("split %d: %q", i, buf.String())
		}
	}
}

func TestWin32InputModeFilterStreaming(t *testing.T) {
	for _, tt := range []struct{ in, want string }{
		{"plain text", "plain text"},
		{"\x1b[?9001h\x1b[?9001l", ""},
		{"\x1b\x1b[?9001h\x1b[D\x1b[?1004h\x1b[?9001l!", "\x1b\x1b[D\x1b[?1004h!"},
		{"\x1b[?9001x\x1b[?9001", "\x1b[?9001x\x1b[?9001"},
	} {
		for chunk := 1; chunk <= len(tt.in); chunk++ {
			var buf bytes.Buffer
			f := &win32InputModeFilter{w: &buf}
			for off := 0; off < len(tt.in); off += chunk {
				part := tt.in[off:min(off+chunk, len(tt.in))]
				if n, err := f.Write([]byte(part)); err != nil || n != len(part) {
					t.Fatalf("chunk %d: write %d, %v", chunk, n, err)
				}
			}
			if err := f.Flush(); err != nil {
				t.Fatal(err)
			}
			if got := buf.String(); got != tt.want {
				t.Fatalf("input %q, chunk %d: got %q, want %q", tt.in, chunk, got, tt.want)
			}
		}
	}
}

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) { return len(p) / 2, nil }

func TestWin32InputModeFilterWriteErrors(t *testing.T) {
	writeErr := errors.New("terminal output failed")
	for _, tt := range []struct {
		name string
		out  io.Writer
		want error
	}{
		{"write error", failingWriter{writeErr}, writeErr},
		{"short write", shortWriter{}, io.ErrShortWrite},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := &win32InputModeFilter{w: tt.out}
			if _, err := f.Write([]byte("output")); !errors.Is(err, tt.want) {
				t.Fatalf("write error %v, want %v", err, tt.want)
			}
			if _, err := f.Write([]byte("\x1b[?900")); err != nil {
				t.Fatal(err)
			}
			if err := f.Flush(); !errors.Is(err, tt.want) {
				t.Fatalf("flush error %v, want %v", err, tt.want)
			}
		})
	}
}

var vtSequence = regexp.MustCompile("\x1b(\\[[0-9;?]*[ -/]*[@-~]|\\][^\a\x1b]*(\a|\x1b\\\\)|[@-Z\\\\-_])")

// TestWindowsTTYKeys types into `gam tty` through a pseudoconsole the bytes
// a VT terminal sends for editing keys. The pseudoconsole stands in for an
// SSH session or any terminal without win32-input-mode; an automated run
// cannot type into a real console window.
func TestWindowsTTYKeys(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ws := t.TempDir()
	m, err := machine.OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeTestResource(t, m)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	start := func(args ...string) (*machine.Terminal, func() string) {
		t.Helper()
		t.Setenv(ttyHelperEnv, strings.Join(append([]string{"tty", "--workspace", ws, "--"}, args...), "\x1f"))
		term, err := m.StartTerminal(ctx, machine.Command{Args: []string{exe, "-test.run=^TestWindowsTTYHelper$"}}, machine.TerminalSize{Rows: 24, Cols: 80})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { closeTestResource(t, term) })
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
		text := func() string {
			mu.Lock()
			defer mu.Unlock()
			return strings.NewReplacer("\r", "", "\n", "").Replace(vtSequence.ReplaceAllString(out.String(), ""))
		}
		return term, text
	}
	typeLine := func(term *machine.Terminal, text func() string, keys, want string) {
		t.Helper()
		if _, err := term.Write([]byte(keys)); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(15 * time.Second); !strings.Contains(text(), want); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("keys %q: never saw %q: %q", keys, want, text())
			}
		}
	}

	term, text := start("powershell.exe", "-NoLogo", "-NoProfile", "-Command",
		`while ($true) { $l = [Console]::ReadLine(); if ($l -eq 'q') { exit 5 }; 'line:{0}:' -f $l }`)
	// Retype until the inner shell answers: it may not be reading yet.
	for i := 0; !strings.Contains(text(), "line:ready:"); i++ {
		if i == 60 || ctx.Err() != nil {
			t.Fatalf("shell not reading: %q", text())
		}
		if _, err := term.Write([]byte("ready\r")); err != nil {
			t.Fatal(err)
		}
		time.Sleep(500 * time.Millisecond)
	}
	typeLine(term, text, "k1X\x7f\r", "line:k1:")            // Backspace (DEL)
	typeLine(term, text, "k3\x1b[D2\r", "line:k23:")         // Left arrow
	typeLine(term, text, "xy\x1b[H>\x1b[F<\r", "line:>xy<:") // Home and End
	if _, err = term.Write([]byte("q\r")); err != nil {
		t.Fatal(err)
	}
	r, err := term.Wait(ctx)
	if err != nil || r.ExitCode != 5 {
		t.Fatalf("gam tty exit: %+v %v; output %q", r, err, text())
	}

	// Ctrl+C in raw mode is input for the inner program, which the inner
	// pseudoconsole delivers to it as CTRL_C_EVENT; gam tty itself keeps
	// running and reports the program's exit. ping stops early on Ctrl+C.
	term, text = start("ping.exe", "-n", "60", "127.0.0.1")
	for deadline := time.Now().Add(15 * time.Second); strings.Count(text(), "127.0.0.1") < 3; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("ping not running: %q", text())
		}
	}
	interrupted := time.Now()
	if _, err = term.Write([]byte("\x03")); err != nil {
		t.Fatal(err)
	}
	r, err = term.Wait(ctx)
	if err != nil || r.Cancelled || time.Since(interrupted) > 10*time.Second {
		t.Fatalf("gam tty after Ctrl+C: %+v %v after %v; output %q", r, err, time.Since(interrupted), text())
	}
	t.Logf("Ctrl+C: gam tty exit code %d after %v", r.ExitCode, time.Since(interrupted))
}
