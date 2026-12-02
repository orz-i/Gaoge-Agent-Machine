//go:build darwin || linux

package machine

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"
)

func TestTerminalInteractive(t *testing.T) {
	m, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeTerminalTestResource(t, m)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	term, err := m.StartTerminal(ctx, Command{Args: []string{"/bin/sh", "-c", "stty size; read x; printf 'received:%s' \"$x\""}}, TerminalSize{Rows: 31, Cols: 91})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTerminalTestResource(t, term)
	if _, err = term.Write([]byte("hello\n")); err != nil {
		t.Fatal(err)
	}
	out := make(chan string, 1)
	readErr := make(chan error, 1)
	go func() { b, err := io.ReadAll(term); out <- string(b); readErr <- err }()
	result, err := term.Wait(ctx)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("terminal result: %+v %v", result, err)
	}
	select {
	case text := <-out:
		if err := <-readErr; err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(text, "31 91") || !strings.Contains(text, "received:hello") {
			t.Fatalf("unexpected terminal output: %q", text)
		}
	case <-ctx.Done():
		t.Fatal("terminal output did not finish")
	}
}

func TestMachineClosesTerminal(t *testing.T) {
	m, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeTerminalTestResource(t, m)
	term, err := m.StartTerminal(context.Background(), Command{Args: []string{"/bin/sh", "-c", "sleep 30"}}, TerminalSize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTerminalTestResource(t, term)
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	result, err := term.Wait(ctx)
	if err != nil || result.ExitCode == 0 {
		t.Fatalf("terminal still running: %+v %v", result, err)
	}
	if _, err = term.Write([]byte("x")); err == nil {
		t.Fatal("closed PTY remained writable")
	}
}

func TestMachineReclaimsExitedTerminal(t *testing.T) {
	m, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeTerminalTestResource(t, m)
	term, err := m.StartTerminal(context.Background(), Command{Args: []string{"/bin/sh", "-c", "true"}}, TerminalSize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTerminalTestResource(t, term)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := term.Wait(ctx)
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("terminal result: %+v %v", result, err)
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = term.Write([]byte("x")); err == nil {
		t.Fatal("exited terminal was not reclaimed")
	}
}
