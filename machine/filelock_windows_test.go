package machine

import (
	"bufio"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestWindowsLockContention(t *testing.T) {
	file := filepath.Join(t.TempDir(), "worker.lock")
	held, err := lockFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tryLockFile(file); !errors.Is(err, errLockHeld) {
		t.Fatalf("second handle: got %v, want errLockHeld", err)
	}
	acquired := make(chan *os.File)
	go func() {
		f, err := lockFile(file)
		if err != nil {
			t.Error(err)
		}
		acquired <- f
	}()
	select {
	case <-acquired:
		t.Fatal("blocking lock acquired while held")
	case <-time.After(200 * time.Millisecond):
	}
	if err = held.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case f := <-acquired:
		if f == nil {
			t.FailNow()
		}
		closeOwnedTestResource(t, f)
	case <-time.After(5 * time.Second):
		t.Fatal("blocking lock not acquired after release")
	}
	f, err := tryLockFile(file)
	if err != nil {
		t.Fatalf("released lock: %v", err)
	}
	closeOwnedTestResource(t, f)
}

// The lock handle must not leak into child processes (close-on-exec), and
// the held lock file may be removed as on Unix.
func TestWindowsLockHandle(t *testing.T) {
	file := filepath.Join(t.TempDir(), "worker.lock")
	f, err := lockFile(file)
	if err != nil {
		t.Fatal(err)
	}
	defer closeOwnedTestResource(t, f)
	var flags uint32
	proc := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetHandleInformation")
	if r, _, e := proc.Call(f.Fd(), uintptr(unsafe.Pointer(&flags))); r == 0 {
		t.Fatal(e)
	}
	if flags&windows.HANDLE_FLAG_INHERIT != 0 {
		t.Error("lock handle is inheritable")
	}
	if err = os.Remove(file); err != nil {
		t.Fatalf("remove held lock file: %v", err)
	}
}

// TestWindowsLockHelper holds the lock named by GAM_TEST_LOCK until stdin
// closes; it only runs as the child of TestWindowsLockAcrossProcesses.
func TestWindowsLockHelper(t *testing.T) {
	file := os.Getenv("GAM_TEST_LOCK")
	if file == "" {
		t.Skip("helper process only")
	}
	f, err := lockFile(file)
	if err != nil {
		t.Fatal(err)
	}
	defer closeOwnedTestResource(t, f)
	if _, err = os.Stdout.WriteString("locked\n"); err != nil {
		t.Fatal(err)
	}
	if _, err = bufio.NewReader(os.Stdin).ReadString('\n'); err != nil && !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
}

func TestWindowsLockAcrossProcesses(t *testing.T) {
	file := filepath.Join(t.TempDir(), "worker.lock")
	cmd := exec.Command(os.Args[0], "-test.run=^TestWindowsLockHelper$")
	cmd.Env = append(os.Environ(), "GAM_TEST_LOCK="+file)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer stopOperationTestProcess(t, cmd)
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "locked\n" {
		t.Fatalf("helper: %q %v", line, err)
	}
	if _, err = tryLockFile(file); !errors.Is(err, errLockHeld) {
		t.Fatalf("lock held by another process: got %v, want errLockHeld", err)
	}
	closeOwnedTestResource(t, stdin)
	if err = cmd.Wait(); err != nil {
		t.Fatalf("helper: %v", err)
	}
	f, err := tryLockFile(file)
	if err != nil {
		t.Fatalf("lock after helper exit: %v", err)
	}
	closeOwnedTestResource(t, f)
}
