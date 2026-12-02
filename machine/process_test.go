//go:build darwin || linux

package machine

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLocalProcessResult(t *testing.T) {
	m, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeOwnedTestResource(t, m)
	if err = m.MkdirAll("sub"); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	result, err := m.Run(context.Background(), Command{Args: []string{"/bin/sh", "-c", "cat; printf '%s' error >&2; printf done > result; exit 7"}, Dir: "sub"}, Streams{Stdin: strings.NewReader("input"), Stdout: &stdout, Stderr: &stderr})
	if err != nil || result.ExitCode != 7 || result.Cancelled || stdout.String() != "input" || stderr.String() != "error" {
		t.Fatalf("result: %+v stdout=%q stderr=%q err=%v", result, stdout.String(), stderr.String(), err)
	}
	data, err := os.ReadFile(filepath.Join(m.Info().Workspace, "sub", "result"))
	if err != nil || string(data) != "done" {
		t.Fatalf("result file: %q %v", data, err)
	}
	if _, err = m.Run(context.Background(), Command{Args: []string{"/bin/true"}, Dir: "../"}, Streams{}); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("dir escape: %v", err)
	}
}

func TestProcessCancellation(t *testing.T) {
	m, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeOwnedTestResource(t, m)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	result, err := m.Run(ctx, Command{Args: []string{"/bin/sh", "-c", "sleep 30 & wait"}}, Streams{})
	if err != nil || !result.Cancelled || result.Signal == "" || result.ExitCode != -1 || time.Since(start) > 5*time.Second {
		t.Fatalf("cancel: %+v %v elapsed=%s", result, err, time.Since(start))
	}
}

type notifyingWriter struct{ ready chan struct{} }

func (w notifyingWriter) Write(p []byte) (int, error) {
	select {
	case <-w.ready:
	default:
		close(w.ready)
	}
	return len(p), nil
}

func TestCloseCancelsRunningProcess(t *testing.T) {
	m, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeOwnedTestResource(t, m)
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		r, err := m.Run(context.Background(), Command{Args: []string{"/bin/sh", "-c", "printf ready; sleep 30 & wait"}}, Streams{Stdout: notifyingWriter{ready}})
		if err == nil && !r.Cancelled {
			err = errors.New("process was not cancelled")
		}
		done <- err
	}()
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("process did not start")
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if _, err = m.Run(context.Background(), Command{Args: []string{"/bin/true"}}, Streams{}); !errors.Is(err, ErrClosed) {
		t.Fatalf("run after close: %v", err)
	}
}
