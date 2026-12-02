package machine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// terminalOutput collects terminal output until EOF on a separate goroutine.
type terminalOutput struct {
	mu   sync.Mutex
	buf  bytes.Buffer
	done chan struct{}
	err  error
}

func readTerminal(t *Terminal) *terminalOutput {
	o := &terminalOutput{done: make(chan struct{})}
	go func() {
		defer close(o.done)
		b := make([]byte, 4096)
		for {
			n, err := t.Read(b)
			o.mu.Lock()
			o.buf.Write(b[:n])
			o.mu.Unlock()
			if err != nil {
				if !errors.Is(err, io.EOF) {
					o.err = err
				}
				return
			}
		}
	}()
	return o
}

func (o *terminalOutput) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}

// waitFor polls until the output matches re and returns the submatches.
func (o *terminalOutput) waitFor(t *testing.T, re *regexp.Regexp) []string {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if m := re.FindStringSubmatch(o.String()); m != nil {
			return m
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("terminal output never matched %s: %q", re, o.String())
	return nil
}

func ptyPowershell(script string) Command {
	return Command{Args: []string{"powershell.exe", "-NoLogo", "-NoProfile", "-Command", script}}
}

func TestWindowsTerminalInteractive(t *testing.T) {
	m, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeTerminalTestResource(t, m)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	script := `function size { 'size:{0}x{1}' -f [Console]::WindowHeight, [Console]::WindowWidth }
size; $x = [Console]::ReadLine(); size; 'received:' + $x; exit 7`
	term, err := m.StartTerminal(ctx, ptyPowershell(script), TerminalSize{Rows: 31, Cols: 91})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTerminalTestResource(t, term)
	out := readTerminal(term)
	out.waitFor(t, regexp.MustCompile(`size:31x91`))
	if err = term.Resize(TerminalSize{Rows: 40, Cols: 100}); err != nil {
		t.Fatal(err)
	}
	if _, err = term.Write([]byte("hello\r")); err != nil {
		t.Fatal(err)
	}
	result, err := term.Wait(ctx)
	if err != nil || result.ExitCode != 7 || result.Cancelled || result.StartedAt.IsZero() || result.FinishedAt.Before(result.StartedAt) {
		t.Fatalf("terminal result: %+v %v", result, err)
	}
	select {
	case <-out.done:
	case <-ctx.Done():
		t.Fatalf("terminal output did not reach EOF: %q", out.String())
	}
	if out.err != nil {
		t.Fatal(out.err)
	}
	text := out.String()
	if !strings.Contains(text, "size:40x100") || !strings.Contains(text, "received:hello") {
		t.Fatalf("unexpected terminal output: %q", text)
	}
	if err = term.Resize(TerminalSize{Rows: 24, Cols: 80}); err != nil {
		t.Fatalf("resize after exit: %v", err)
	}
	if err = term.Close(); err != nil {
		t.Fatal(err)
	}
	if err = term.Resize(TerminalSize{Rows: 24, Cols: 80}); err == nil {
		t.Fatal("closed terminal accepted resize")
	}
}

func TestWindowsTerminalCmdEcho(t *testing.T) {
	m, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeTerminalTestResource(t, m)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	term, err := m.StartTerminal(ctx, Command{Args: []string{"cmd.exe", "/d", "/q", "/k"}}, TerminalSize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTerminalTestResource(t, term)
	out := readTerminal(term)
	if _, err = term.Write([]byte("echo marker-%OS%\rexit 3\r")); err != nil {
		t.Fatal(err)
	}
	out.waitFor(t, regexp.MustCompile(`marker-Windows_NT`))
	result, err := term.Wait(ctx)
	if err != nil || result.ExitCode != 3 || result.Cancelled {
		t.Fatalf("terminal result: %+v %v", result, err)
	}
}

// Closing a running terminal terminates the whole process tree.
func TestWindowsTerminalCloseKillsTree(t *testing.T) {
	m, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeTerminalTestResource(t, m)
	script := `$p = Start-Process ping.exe -ArgumentList '-n','120','127.0.0.1' -NoNewWindow -PassThru; 'child:' + $p.Id; Start-Sleep 120`
	term, err := m.StartTerminal(context.Background(), ptyPowershell(script), TerminalSize{Rows: 24, Cols: 200})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTerminalTestResource(t, term)
	out := readTerminal(term)
	match := out.waitFor(t, regexp.MustCompile(`child:(\d+)`))
	pid, err := strconv.ParseUint(match[1], 10, 32)
	if err != nil {
		t.Fatal(err)
	}
	child, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		t.Fatalf("open child %d: %v", pid, err)
	}
	defer closeTerminalTestHandle(t, child)
	if err = term.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := term.Wait(ctx)
	if err != nil || result.ExitCode != -1 || !result.Cancelled {
		t.Fatalf("terminal result: %+v %v", result, err)
	}
	if ev, err := windows.WaitForSingleObject(child, 5000); err != nil || ev != windows.WAIT_OBJECT_0 {
		t.Fatalf("descendant %d survived close: %d %v", pid, ev, err)
	}
	select {
	case <-out.done:
	case <-time.After(5 * time.Second):
		t.Fatal("reader did not finish after close")
	}
	if _, err = term.Write([]byte("x")); err == nil {
		t.Fatal("closed PTY remained writable")
	}
}

func TestWindowsTerminalContextCancel(t *testing.T) {
	m, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeTerminalTestResource(t, m)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	term, err := m.StartTerminal(ctx, Command{Args: []string{"ping.exe", "-n", "120", "127.0.0.1"}}, TerminalSize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTerminalTestResource(t, term)
	out := readTerminal(term)
	out.waitFor(t, regexp.MustCompile(`127\.0\.0\.1`))
	cancel()
	wctx, wcancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer wcancel()
	result, err := term.Wait(wctx)
	if err != nil || result.ExitCode != -1 || !result.Cancelled {
		t.Fatalf("terminal result: %+v %v", result, err)
	}
	// The process side closed, so the remaining output drains to EOF.
	select {
	case <-out.done:
	case <-wctx.Done():
		t.Fatal("output did not reach EOF after cancellation")
	}
}

func TestWindowsMachineClosesTerminal(t *testing.T) {
	m, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeTerminalTestResource(t, m)
	term, err := m.StartTerminal(context.Background(), Command{Args: []string{"ping.exe", "-n", "120", "127.0.0.1"}}, TerminalSize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTerminalTestResource(t, term)
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := term.Wait(ctx)
	if err != nil || result.ExitCode == 0 || !result.Cancelled {
		t.Fatalf("terminal still running: %+v %v", result, err)
	}
	if _, err = term.Write([]byte("x")); err == nil {
		t.Fatal("closed PTY remained writable")
	}
}

func TestWindowsMachineReclaimsExitedTerminal(t *testing.T) {
	m, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeTerminalTestResource(t, m)
	term, err := m.StartTerminal(context.Background(), Command{Args: []string{"cmd.exe", "/d", "/c", "exit 0"}}, TerminalSize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTerminalTestResource(t, term)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	result, err := term.Wait(ctx)
	if err != nil || result.ExitCode != 0 || result.Cancelled {
		t.Fatalf("terminal result: %+v %v", result, err)
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = term.Write([]byte("x")); err == nil {
		t.Fatal("exited terminal was not reclaimed")
	}
}

// Exited, running and unread terminals release every goroutine on Close.
func TestWindowsTerminalNoGoroutineLeak(t *testing.T) {
	m, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeTerminalTestResource(t, m)
	before := runtime.NumGoroutine()
	for _, args := range [][]string{
		{"cmd.exe", "/d", "/c", "echo done"},
		{"ping.exe", "-n", "120", "127.0.0.1"},
	} {
		term, err := m.StartTerminal(context.Background(), Command{Args: args}, TerminalSize{Rows: 24, Cols: 80})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
		if err = term.Close(); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > before {
		t.Fatalf("goroutines: %d before, %d after close", before, n)
	}
}

func TestWindowsTerminalStartErrors(t *testing.T) {
	m, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeTerminalTestResource(t, m)
	ctx := context.Background()
	cmd := Command{Args: []string{"cmd.exe", "/d", "/c", "exit 0"}}
	for _, size := range []TerminalSize{{Rows: 0, Cols: 80}, {Rows: 24, Cols: 0}, {Rows: 40000, Cols: 80}} {
		if term, err := m.StartTerminal(ctx, cmd, size); err == nil {
			closeTerminalTestResource(t, term)
			t.Errorf("accepted terminal size %+v", size)
		}
	}
	if term, err := m.StartTerminal(ctx, Command{Args: []string{"gam-no-such-program.exe"}}, TerminalSize{Rows: 24, Cols: 80}); err == nil {
		closeTerminalTestResource(t, term)
		t.Fatal("started a missing program")
	}
	term, err := m.StartTerminal(ctx, cmd, TerminalSize{Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTerminalTestResource(t, term)
	if err = term.Resize(TerminalSize{Rows: 0, Cols: 80}); err == nil {
		t.Fatal("accepted zero resize")
	}
	if err = term.Resize(TerminalSize{Rows: 24, Cols: 40000}); err == nil {
		t.Fatal("accepted oversized resize")
	}
}

// A relative argv[0] resolves against the workspace and PATHEXT, as in Run,
// never against GAM's own working directory.
func TestWindowsTerminalRelativeExecutable(t *testing.T) {
	hostname, err := os.ReadFile(filepath.Join(os.Getenv("SystemRoot"), "System32", "hostname.exe"))
	if err != nil {
		t.Fatal(err)
	}
	ws, cwd := t.TempDir(), t.TempDir()
	for _, p := range []string{filepath.Join(ws, "tools", "hn.exe"), filepath.Join(cwd, "tools", "outside.exe")} {
		if err = os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(p, hostname, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(cwd)
	m, err := OpenLocal(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer closeTerminalTestResource(t, m)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for _, name := range []string{`tools\hn.exe`, `tools\hn`, `tools/hn`} {
		req := Command{Args: []string{name}}
		if run, err := m.Run(ctx, req, Streams{}); err != nil || run.ExitCode != 0 {
			t.Fatalf("Run %s: %+v %v", name, run, err)
		}
		term, err := m.StartTerminal(ctx, req, TerminalSize{Rows: 24, Cols: 80})
		if err != nil {
			t.Fatalf("StartTerminal %s: %v", name, err)
		}
		out := readTerminal(term)
		result, err := term.Wait(ctx)
		closeTerminalTestResource(t, term)
		<-out.done
		if err != nil || result.ExitCode != 0 || result.Cancelled {
			t.Fatalf("terminal %s: %+v %v", name, result, err)
		}
	}
	for _, name := range []string{`tools\outside.exe`, `tools\outside`} {
		req := Command{Args: []string{name}}
		if _, err := m.Run(ctx, req, Streams{}); err == nil {
			t.Fatalf("Run %s used GAM's working directory", name)
		}
		if term, err := m.StartTerminal(ctx, req, TerminalSize{Rows: 24, Cols: 80}); err == nil {
			closeTerminalTestResource(t, term)
			t.Fatalf("StartTerminal %s used GAM's working directory", name)
		}
	}
}

// A waiter that sees the process exit and then closes the job must observe
// the delivered termination, whatever the scheduling of terminate.
func TestWindowsConptyJobTerminateOrdering(t *testing.T) {
	for i := 0; i < 20; i++ {
		job, err := newConptyJob()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("ping.exe", "-n", "60", "127.0.0.1")
		if err = cmd.Start(); err != nil {
			if closeErr := job.close(); closeErr != nil {
				t.Error(closeErr)
			}
			t.Fatal(err)
		}
		proc, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
		if err != nil {
			t.Fatal(err)
		}
		if err = windows.AssignProcessToJobObject(job.handle, proc); err != nil {
			t.Fatal(err)
		}
		var delivered atomic.Bool
		go job.terminate(proc, &delivered)
		if _, err = windows.WaitForSingleObject(proc, 10000); err != nil {
			t.Fatal(err)
		}
		if err = job.close(); err != nil {
			t.Fatal(err)
		}
		if !delivered.Load() {
			t.Fatalf("iteration %d: process exited from terminate but delivery was not recorded", i)
		}
		closeTerminalTestHandle(t, proc)
		var exitErr *exec.ExitError
		if err = cmd.Wait(); !errors.As(err, &exitErr) {
			t.Fatalf("terminated terminal process wait: %v", err)
		}
	}
}

func closeTerminalTestHandle(t *testing.T, handle windows.Handle) {
	t.Helper()
	if err := windows.CloseHandle(handle); err != nil {
		t.Errorf("close terminal test handle: %v", err)
	}
}

func TestWindowsConPTYCloseReleasesPipeHandles(t *testing.T) {
	pty, err := newConPTY(windows.Coord{X: 80, Y: 24})
	if err != nil {
		t.Fatal(err)
	}
	defer closeTerminalTestResource(t, pty)
	handles := []windows.Handle{windows.Handle(pty.in.Fd()), windows.Handle(pty.out.Fd())}
	for _, handle := range handles {
		if kind, err := windows.GetFileType(handle); err != nil || kind != windows.FILE_TYPE_PIPE {
			t.Fatalf("pseudoconsole host pipe type = %d, %v", kind, err)
		}
	}
	if err := pty.Close(); err != nil {
		t.Fatal(err)
	}
	for _, handle := range handles {
		if _, err := windows.GetFileType(handle); !errors.Is(err, windows.ERROR_INVALID_HANDLE) {
			t.Fatalf("closed pseudoconsole retained pipe handle %d: %v", handle, err)
		}
	}
	if err := pty.Resize(TerminalSize{Rows: 24, Cols: 80}); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("resize released pseudoconsole = %v", err)
	}
	pty.mu.Lock()
	console := pty.console
	pty.mu.Unlock()
	if console != 0 {
		t.Fatal("pseudoconsole handle was not cleared")
	}
}
