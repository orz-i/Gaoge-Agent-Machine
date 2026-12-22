package integration

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/windows"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
)

var (
	kernel32         = windows.NewLazySystemDLL("kernel32.dll")
	user32           = windows.NewLazySystemDLL("user32.dll")
	attachConsole    = kernel32.NewProc("AttachConsole")
	getConsoleWindow = kernel32.NewProc("GetConsoleWindow")
	postMessage      = user32.NewProc("PostMessageW")
)

const wmClose = 0x0010

// killConsoleTestProcess waits for a concurrent Wait before deciding whether a
// Kill error is meaningful: Windows can reject Kill after the process exited.
func killConsoleTestProcess(t *testing.T, process *os.Process, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
		return
	default:
	}
	killErr := process.Kill()
	select {
	case <-done:
		// The process has been reaped. Its business exit status is checked by
		// the caller; a racing Kill adds no further cleanup failure.
	case <-time.After(2 * time.Second):
		t.Errorf("console process did not exit during cleanup: kill=%v", killErr)
	}
}

// TestMain lets the test binary act as the helper that closes the service's
// console window: a process can only reach a console it is attached to.
func TestMain(m *testing.M) {
	if pid := os.Getenv("GAM_TEST_CLOSE_CONSOLE"); pid != "" {
		os.Exit(closeConsoleOf(pid))
	}
	os.Exit(m.Run())
}

func closeConsoleOf(pid string) int {
	id, err := strconv.ParseUint(pid, 10, 32)
	if err != nil {
		return 2
	}
	// The helper starts detached, so it can attach to the target directly.
	if r, _, err := attachConsole.Call(uintptr(id)); r == 0 {
		fmt.Println("attach:", err)
		return 3
	}
	hwnd, _, callErr := getConsoleWindow.Call()
	if hwnd == 0 {
		fmt.Println("no console window:", callErr)
		return 4
	}
	// Closing the window sends CTRL_CLOSE_EVENT to every attached process,
	// this helper included; report first.
	fmt.Println("closing")
	if r, _, err := postMessage.Call(hwnd, wmClose, 0, 0); r == 0 {
		fmt.Println("post:", err)
		return 5
	}
	time.Sleep(10 * time.Second)
	return 0
}

func browserProfiles(t *testing.T) map[string]bool {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(os.TempDir(), "gam-browser-profile-*"))
	if err != nil {
		t.Fatal(err)
	}
	set := map[string]bool{}
	for _, p := range found {
		set[p] = true
	}
	return set
}

// Closing the console window of `gam serve` must shut the service down
// gracefully within the few seconds Windows allows a console process after
// CTRL_CLOSE_EVENT, reclaiming the private browser profile.
func TestServeConsoleClose(t *testing.T) {
	binary, browser := os.Getenv("GAM_SERVER_BINARY"), os.Getenv("GAM_BROWSER_EXECUTABLE")
	if binary == "" || browser == "" {
		t.Skip("set GAM_SERVER_BINARY and GAM_BROWSER_EXECUTABLE")
	}
	args, token := computerServiceArgs(t)
	args = append([]string{"serve", "--listen", "127.0.0.1:0", "--browser-executable", browser, "--browser-origin", "http://127.0.0.1:9"}, args...)
	cmd := exec.Command(binary, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_CONSOLE, HideWindow: true}
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var waitErr error
	done := make(chan struct{})
	go func() { waitErr = cmd.Wait(); close(done) }()
	t.Cleanup(func() {
		killConsoleTestProcess(t, cmd.Process, done)
	})
	scan := bufio.NewScanner(out)
	if !scan.Scan() || !strings.HasPrefix(scan.Text(), "http://127.0.0.1:") {
		t.Fatalf("server ready: %q %v", scan.Text(), scan.Err())
	}
	baseURL := scan.Text()
	go func() {
		for scan.Scan() {
		}
	}()
	c, err := client.New(baseURL, token)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	before := browserProfiles(t)
	if _, err = c.OpenBrowserWithOptions(ctx, "local", v1.BrowserOpenRequest{}); err != nil {
		t.Fatal(err)
	}
	var profile string
	for p := range browserProfiles(t) {
		if !before[p] {
			profile = p
		}
	}
	if profile == "" {
		t.Fatal("browser profile not found")
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	helper := exec.Command(self, "-test.run=^$")
	helper.Env = append(os.Environ(), "GAM_TEST_CLOSE_CONSOLE="+strconv.Itoa(cmd.Process.Pid))
	helper.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS}
	report, err := helper.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = helper.Start(); err != nil {
		t.Fatal(err)
	}
	helperDone := make(chan struct{})
	var helperWaitErr error
	go func() { helperWaitErr = helper.Wait(); close(helperDone) }()
	defer func() {
		killConsoleTestProcess(t, helper.Process, helperDone)
		// The helper receives the console close event too, or is killed here.
		var exitErr *exec.ExitError
		select {
		case <-helperDone:
			if helperWaitErr != nil && !errors.As(helperWaitErr, &exitErr) {
				t.Errorf("wait for console helper: %v", helperWaitErr)
			}
		default:
		}
	}()
	line, err := bufio.NewReader(report).ReadString('\n')
	if err != nil {
		t.Fatalf("read console helper readiness: %v", err)
	}
	if strings.TrimSpace(line) != "closing" {
		t.Fatalf("close console helper: %q", line)
	}
	start := time.Now()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("service did not exit after console close")
	}
	// Exit status 0 means runServe returned; Windows ending the process
	// after the handler deadline reports STATUS_CONTROL_C_EXIT instead.
	t.Logf("service exited %v after console close: %v", time.Since(start).Round(time.Millisecond), waitErr)
	if waitErr != nil {
		t.Errorf("service exit: %v", waitErr)
	}
	if _, err = os.Stat(profile); !os.IsNotExist(err) {
		t.Errorf("browser profile survived console close: %v", err)
	}
}
