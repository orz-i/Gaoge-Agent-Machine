package machine

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// GAM-16: Windows ports of process_test.go, plus process-tree checks.

func powershell(script string) []string {
	return []string{"powershell.exe", "-NoProfile", "-NonInteractive", "-Command", script}
}

func TestWindowsProcessResult(t *testing.T) {
	m, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeOwnedTestResource(t, m)
	if err = m.MkdirAll("sub"); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	script := "[Console]::Out.Write([Console]::In.ReadToEnd()); [Console]::Error.Write('error'); Set-Content -NoNewline -Path result -Value done; exit 7"
	result, err := m.Run(context.Background(), Command{Args: powershell(script), Dir: "sub"}, Streams{Stdin: strings.NewReader("input"), Stdout: &stdout, Stderr: &stderr})
	if err != nil || result.ExitCode != 7 || result.Cancelled || result.Signal != "" || stdout.String() != "input" || stderr.String() != "error" {
		t.Fatalf("result: %+v stdout=%q stderr=%q err=%v", result, stdout.String(), stderr.String(), err)
	}
	data, err := os.ReadFile(filepath.Join(m.Info().Workspace, "sub", "result"))
	if err != nil || string(data) != "done" {
		t.Fatalf("result file: %q %v", data, err)
	}
	if _, err = m.Run(context.Background(), Command{Args: []string{"cmd.exe", "/c", "exit 0"}, Dir: "../"}, Streams{}); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("dir escape: %v", err)
	}
	if _, err = m.Run(context.Background(), Command{Args: []string{filepath.Join(t.TempDir(), "missing.exe")}}, Streams{}); err == nil {
		t.Fatal("started a missing executable")
	}
}

func TestWindowsProcessExitCodes(t *testing.T) {
	m, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeOwnedTestResource(t, m)
	// The last code equals jobTerminatedExitCode: exiting with it without a
	// GAM cancellation is still a normal result.
	for _, code := range []int{0, 1, 7, 255, 1000, jobTerminatedExitCode} {
		var stdout, stderr bytes.Buffer
		args := []string{"cmd.exe", "/d", "/c", "echo out& echo err 1>&2& exit " + strconv.Itoa(code)}
		result, err := m.Run(context.Background(), Command{Args: args}, Streams{Stdout: &stdout, Stderr: &stderr})
		if err != nil || result.ExitCode != code || result.Cancelled || result.Signal != "" {
			t.Errorf("exit %d: %+v %v", code, result, err)
		}
		if strings.TrimSpace(stdout.String()) != "out" || strings.TrimSpace(stderr.String()) != "err" {
			t.Errorf("exit %d: stdout=%q stderr=%q", code, stdout.String(), stderr.String())
		}
		if result.StartedAt.IsZero() || result.FinishedAt.Before(result.StartedAt) {
			t.Errorf("exit %d: times %+v", code, result)
		}
	}
}

func TestWindowsProcessLargeOutput(t *testing.T) {
	m, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeOwnedTestResource(t, m)
	var stdout, stderr bytes.Buffer
	script := "[Console]::Out.Write('o' * 4MB); [Console]::Error.Write('e' * 2MB); [Console]::Out.Write('end')"
	result, err := m.Run(context.Background(), Command{Args: powershell(script)}, Streams{Stdout: &stdout, Stderr: &stderr})
	if err != nil || result.ExitCode != 0 || result.Cancelled {
		t.Fatalf("result: %+v %v", result, err)
	}
	if stdout.Len() != 4<<20+3 || !strings.HasSuffix(stdout.String(), "end") || strings.Trim(stdout.String()[:4<<20], "o") != "" {
		t.Fatalf("stdout: %d bytes", stdout.Len())
	}
	if stderr.Len() != 2<<20 || strings.Trim(stderr.String(), "e") != "" {
		t.Fatalf("stderr: %d bytes", stderr.Len())
	}
}

func TestWindowsProcessTimeout(t *testing.T) {
	m, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeOwnedTestResource(t, m)
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	result, err := m.Run(ctx, Command{Args: []string{"cmd.exe", "/d", "/c", "ping -n 30 127.0.0.1 >nul"}}, Streams{})
	if err != nil || !result.Cancelled || result.ExitCode != -1 || result.Signal != "" || time.Since(start) > 5*time.Second {
		t.Fatalf("timeout: %+v %v elapsed=%s", result, err, time.Since(start))
	}
}

// Cancellation must terminate descendants, not only the direct child.
func TestWindowsCancelKillsGrandchild(t *testing.T) {
	ws := t.TempDir()
	m, err := OpenLocal(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer closeOwnedTestResource(t, m)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	script := "$p = Start-Process -PassThru -NoNewWindow -FilePath ping.exe -ArgumentList '-n','60','127.0.0.1'; " +
		"Set-Content -Path pid.tmp -Value $p.Id; Move-Item pid.tmp pid; Wait-Process -Id $p.Id"
	type outcome struct {
		result ProcessResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		r, err := m.Run(ctx, Command{Args: powershell(script)}, Streams{})
		done <- outcome{r, err}
	}()
	pid := waitPIDFile(t, filepath.Join(ws, "pid"), done)
	// Holding a handle keeps the PID from being reused and lets the test
	// observe the grandchild's own exit code.
	grandchild, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		t.Fatalf("open grandchild %d: %v", pid, err)
	}
	defer closeOperationTestHandle(t, grandchild)
	start := time.Now()
	cancel()
	var got outcome
	select {
	case got = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	if got.err != nil || !got.result.Cancelled || got.result.ExitCode != -1 || time.Since(start) > 5*time.Second {
		t.Fatalf("cancel: %+v %v elapsed=%s", got.result, got.err, time.Since(start))
	}
	if event, err := windows.WaitForSingleObject(grandchild, 5000); err != nil || event != windows.WAIT_OBJECT_0 {
		t.Fatalf("grandchild %d still running: event=%d err=%v", pid, event, err)
	}
	var code uint32
	if err = windows.GetExitCodeProcess(grandchild, &code); err != nil || code != jobTerminatedExitCode {
		t.Fatalf("grandchild exit code: %#x %v", code, err)
	}
}

func waitPIDFile[T any](t *testing.T, path string, done <-chan T) uint32 {
	t.Helper()
	deadline := time.After(30 * time.Second)
	for {
		if data, err := os.ReadFile(path); err == nil {
			pid, err := strconv.ParseUint(strings.TrimSpace(string(data)), 10, 32)
			if err != nil {
				t.Fatalf("pid file %q: %v", data, err)
			}
			return uint32(pid)
		}
		select {
		case r := <-done:
			t.Fatalf("process exited before writing pid: %+v", r)
		case <-deadline:
			t.Fatal("grandchild pid was not written")
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// notifyingWriter mirrors the Unix test helper in process_test.go.
type notifyingWriter struct{ ready chan struct{} }

func (w notifyingWriter) Write(p []byte) (int, error) {
	select {
	case <-w.ready:
	default:
		close(w.ready)
	}
	return len(p), nil
}

func TestWindowsCloseCancelsRunningProcess(t *testing.T) {
	m, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeOwnedTestResource(t, m)
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		r, err := m.Run(context.Background(), Command{Args: []string{"cmd.exe", "/d", "/c", "echo ready& ping -n 30 127.0.0.1 >nul"}}, Streams{Stdout: notifyingWriter{ready}})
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
	if _, err = m.Run(context.Background(), Command{Args: []string{"cmd.exe", "/c", "exit 0"}}, Streams{}); !errors.Is(err, ErrClosed) {
		t.Fatalf("run after close: %v", err)
	}
}
