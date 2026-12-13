package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"golang.org/x/sys/windows"
)

// testBrowserHelperEnv makes a child copy of the test binary open a browser,
// report its process and profile, and wait to be terminated.
const testBrowserHelperEnv = "GAM_TEST_BROWSER_HELPER"

func TestMain(m *testing.M) {
	if executable := os.Getenv(testBrowserHelperEnv); executable != "" {
		fmt.Fprintln(os.Stderr, runBrowserHelper(executable))
		os.Exit(1)
	}
	os.Exit(m.Run())
}

type browserHelperInfo struct {
	PID     uint32
	Profile string
}

func TestWindowsBrowserProfileBusyErrors(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		busy bool
	}{
		{"access denied", windows.ERROR_ACCESS_DENIED, true},
		{"sharing violation", windows.ERROR_SHARING_VIOLATION, true},
		{"directory not empty", windows.ERROR_DIR_NOT_EMPTY, true},
		{"not found", windows.ERROR_FILE_NOT_FOUND, false},
		{"other error", errors.New("permanent error"), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := &os.PathError{Op: "unlinkat", Path: "profile", Err: tt.err}
			if got := profileBusy(err); got != tt.busy {
				t.Fatalf("profileBusy(%v) = %v, want %v", err, got, tt.busy)
			}
		})
	}
}

func TestWindowsRemoveBrowserProfileRetriesLockedFile(t *testing.T) {
	profile := filepath.Join(t.TempDir(), "profile")
	if err := os.Mkdir(profile, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(profile, "cache")
	if err := os.WriteFile(path, []byte("cache"), 0o600); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	released := make(chan error, 1)
	go func() {
		time.Sleep(100 * time.Millisecond)
		released <- windows.CloseHandle(h)
	}()
	t.Cleanup(func() {
		if err := <-released; err != nil {
			t.Error(err)
		}
	})
	if err := removeBrowserProfile(profile); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(profile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("profile remains after removing locked file: %v", err)
	}
}

func runBrowserHelper(executable string) error {
	b, err := OpenBrowser(context.Background(), executable)
	if err != nil {
		return err
	}
	info := browserHelperInfo{PID: uint32(chromedp.FromContext(b.ctx).Browser.Process().Pid), Profile: b.tmpDir}
	if err := json.NewEncoder(os.Stdout).Encode(info); err != nil {
		return errors.Join(err, b.Close())
	}
	select {}
}

// A gam serve ended by TerminateProcess (Task Manager, Stop-ScheduledTask)
// runs no cleanup. The kill-on-close job must still end its browser.
func TestBrowserEndsWithTerminatedOwner(t *testing.T) {
	executable := os.Getenv("GAM_BROWSER_EXECUTABLE")
	if executable == "" {
		t.Skip("set GAM_BROWSER_EXECUTABLE to check browser cleanup after owner termination")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, self, "-test.run=^$")
	profileRoot := filepath.Join(t.TempDir(), "browser profiles")
	if err := os.Mkdir(profileRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd.Env = append(os.Environ(), testBrowserHelperEnv+"="+executable, "TEMP="+profileRoot, "TMP="+profileRoot)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var info browserHelperInfo
	defer func() {
		if cmd.ProcessState == nil {
			if err := cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
				t.Error(err)
			}
			waitBrowserHelper(t, cmd)
		}
		if info.Profile != "" {
			if err := removeBrowserProfile(info.Profile); err != nil {
				t.Error(err)
			}
		}
	}()
	if err := json.NewDecoder(out).Decode(&info); err != nil {
		t.Fatalf("browser helper: %v", err)
	}
	if filepath.Dir(info.Profile) != profileRoot {
		t.Fatalf("browser profile %q is outside helper temp directory %q", info.Profile, profileRoot)
	}
	browser, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, info.PID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := windows.CloseHandle(browser); err != nil {
			t.Error(err)
		}
	}()
	if err = cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	waitBrowserHelper(t, cmd)
	event, err := windows.WaitForSingleObject(browser, uint32((10 * time.Second).Milliseconds()))
	if err != nil || event != windows.WAIT_OBJECT_0 {
		if err := windows.TerminateProcess(browser, 1); err != nil {
			t.Error(err)
		}
		t.Fatalf("browser survived its terminated owner: %d %v", event, err)
	}
}

func waitBrowserHelper(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	if err := cmd.Wait(); err != nil {
		var exitErr *exec.ExitError
		// TerminateProcess intentionally gives the helper a nonzero exit code.
		if !errors.As(err, &exitErr) {
			t.Error(err)
		}
	}
}
