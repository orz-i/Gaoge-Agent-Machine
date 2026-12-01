package machine

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

// The GAM-15..18 seams must fail explicitly until they are implemented.
func TestWindowsSeamsUnsupported(t *testing.T) {
	ws := t.TempDir()
	m, err := OpenLocal(ws)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	ctx := context.Background()
	cmd := Command{Args: []string{"cmd.exe", "/c", "exit 0"}}
	_, runErr := m.Run(ctx, cmd, Streams{})
	_, termErr := m.StartTerminal(ctx, cmd, TerminalSize{Rows: 24, Cols: 80})
	_, opsErr := OpenOperations(OperationConfig{Workspace: ws, StateDir: filepath.Join(t.TempDir(), "state")})
	lock := filepath.Join(t.TempDir(), "lock")
	_, lockErr := lockFile(lock)
	_, tryErr := tryLockFile(lock)
	info, err := os.Stat(ws)
	if err != nil {
		t.Fatal(err)
	}
	_, idErr := fileIdentity(ws, info)
	f, err := os.Create(lock)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for name, err := range map[string]error{
		"Run": runErr, "StartTerminal": termErr, "OpenOperations": opsErr,
		"lockFile": lockErr, "tryLockFile": tryErr, "fileIdentity": idErr,
		"startOperationWorker": startOperationWorker(exec.Command("cmd.exe"), f),
		"adoptWorkerLock":      adoptWorkerLock(f),
		"MkdirAllPrivate":      platform.MkdirAllPrivate(filepath.Join(t.TempDir(), "private")),
		"CheckPrivateDir":      platform.CheckPrivateDir(ws),
		"CheckPrivateFile":     platform.CheckPrivateFile(f),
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
