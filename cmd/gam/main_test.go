package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

func closeTestResource(t testing.TB, closer io.Closer) {
	t.Helper()
	if err := closer.Close(); err != nil {
		t.Errorf("close test resource: %v", err)
	}
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

func TestCommandExitCode(t *testing.T) {
	cleanupErr := errors.New("terminal restore failed")
	for _, tt := range []struct {
		name string
		err  error
		code int
		text string
	}{
		{"success", nil, 0, ""},
		{"process exit", exitStatus(7), 7, ""},
		{"command error", cleanupErr, 1, cleanupErr.Error()},
		{"exit with cleanup error", errors.Join(exitStatus(7), cleanupErr), 7, cleanupErr.Error()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var stderr bytes.Buffer
			if code := commandExitCode(tt.err, &stderr); code != tt.code {
				t.Fatalf("exit code %d, want %d", code, tt.code)
			}
			if tt.text == "" && stderr.Len() != 0 {
				t.Fatalf("unexpected diagnostic: %q", stderr.String())
			}
			if !strings.Contains(stderr.String(), tt.text) {
				t.Fatalf("diagnostic %q does not contain %q", stderr.String(), tt.text)
			}
		})
	}
	if code := commandExitCode(cleanupErr, failingWriter{io.ErrClosedPipe}); code != 1 {
		t.Fatalf("failed stderr write changed exit code to %d", code)
	}
}

func TestCLIOutputErrors(t *testing.T) {
	writeErr := errors.New("output failed")
	for _, args := range [][]string{nil, {"help"}, {"version"}, {"container"}, {"operation"}, {"info", "--workspace", t.TempDir()}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			err := run(context.Background(), args, strings.NewReader(""), failingWriter{writeErr}, io.Discard)
			if !errors.Is(err, writeErr) {
				t.Fatalf("output failure lost: %v", err)
			}
		})
	}
}

func TestOperationReceiptPreservesErrors(t *testing.T) {
	writeErr := errors.New("receipt output failed")
	err := writeOperationReceipt(failingWriter{writeErr}, machine.OperationReceipt{ID: "operation"}, machine.ErrOutcomeUnknown)
	if !errors.Is(err, writeErr) || !errors.Is(err, machine.ErrOutcomeUnknown) {
		t.Fatalf("receipt must retain output and operation errors: %v", err)
	}
}

func TestLocalProcessExitStatus(t *testing.T) {
	if os.Getenv("GAM_TEST_CLI_PROCESS") == "1" {
		os.Exit(7)
	}
	t.Setenv("GAM_TEST_CLI_PROCESS", "1")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"run", "--workspace", t.TempDir(), "--", executable, "-test.run=^TestLocalProcessExitStatus$"}
	err = run(context.Background(), args, strings.NewReader(""), io.Discard, io.Discard)
	var status exitStatus
	if !errors.As(err, &status) || status != 7 {
		t.Fatalf("%s local process exit: %v", runtime.GOOS, err)
	}
}
