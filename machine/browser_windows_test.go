package machine

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"golang.org/x/sys/windows"
)

// testBrowserHelperEnv makes a child copy of the test binary open a browser,
// report its process and profile, and wait to be terminated.
const testBrowserHelperEnv = "GAM_TEST_BROWSER_HELPER"

func runBrowserHelper(executable string) error {
	b, err := OpenBrowser(context.Background(), executable)
	if err != nil {
		return err
	}
	fmt.Printf("%d %s\n", chromedp.FromContext(b.ctx).Browser.Process().Pid, b.tmpDir)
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
	cmd := exec.Command(self, "-test.run=^$")
	cmd.Env = append(os.Environ(), testBrowserHelperEnv+"="+executable)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatalf("browser helper: %v", err)
	}
	var pid uint32
	var profile string
	if _, err = fmt.Sscanf(strings.TrimSpace(line), "%d %s", &pid, &profile); err != nil {
		t.Fatalf("browser helper output %q: %v", line, err)
	}
	defer func() {
		if err := removeBrowserProfile(profile); err != nil {
			t.Error(err)
		}
	}()
	browser, err := windows.OpenProcess(windows.SYNCHRONIZE|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(browser)
	if err = cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	event, err := windows.WaitForSingleObject(browser, uint32((10 * time.Second).Milliseconds()))
	if err != nil || event != windows.WAIT_OBJECT_0 {
		_ = windows.TerminateProcess(browser, 1)
		t.Fatalf("browser survived its terminated owner: %d %v", event, err)
	}
}
