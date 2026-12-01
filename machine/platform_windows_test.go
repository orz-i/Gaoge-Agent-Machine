package machine

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The GAM-17 seams must fail explicitly until they are implemented.
func TestWindowsSeamsUnsupported(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for name, err := range map[string]error{
		"operationWorkerSupported": operationWorkerSupported(),
		"startOperationWorker":     startOperationWorker(exec.Command("cmd.exe"), f),
		"adoptWorkerLock":          adoptWorkerLock(f),
	} {
		if !errors.Is(err, ErrUnsupportedPlatform) {
			t.Errorf("%s: got %v, want ErrUnsupportedPlatform", name, err)
		}
	}
}

func TestWindowsBrowserExecutable(t *testing.T) {
	dir := t.TempDir()
	for name, want := range map[string]bool{"chrome.exe": true, "msedge.EXE": true, "chrome": false, "chrome.cmd": false} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := browserExecutable(path, info); got != want {
			t.Errorf("%s: got %t, want %t", name, got, want)
		}
	}
	if _, err := OpenBrowser(context.Background(), filepath.Join(dir, "chrome")); err == nil {
		t.Fatal("accepted a browser executable without .exe")
	}
}

// Submit must report the missing GAM-17 worker as ErrUnsupportedPlatform and
// must not publish a reservation, even though the store itself opens.
func TestWindowsOperationSubmitUnsupported(t *testing.T) {
	worker, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	store, err := OpenOperations(OperationConfig{Workspace: t.TempDir(), StateDir: filepath.Join(t.TempDir(), "s"), WorkerPath: worker})
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Submit(context.Background(), "op1", OperationRequest{Command: Command{Args: []string{"cmd.exe", "/c", "echo hi"}}})
	if !errors.Is(err, ErrUnsupportedPlatform) {
		t.Fatalf("Submit: got %v, want ErrUnsupportedPlatform", err)
	}
	if _, err := store.Query("op1"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Query after failed Submit: got %v, want not exist", err)
	}
}
