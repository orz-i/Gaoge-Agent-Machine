package integration

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"testing"

	"golang.org/x/sys/windows"
)

var (
	kernel32              = windows.NewLazySystemDLL("kernel32.dll")
	attachConsole         = kernel32.NewProc("AttachConsole")
	setConsoleCtrlHandler = kernel32.NewProc("SetConsoleCtrlHandler")
)

// TestMain lets the test binary act as the helper that delivers a console
// control event: Windows has no signals, and a process can only generate a
// console event for a console it is attached to.
func TestMain(m *testing.M) {
	if pid := os.Getenv("GAM_TEST_CTRL_BREAK"); pid != "" {
		os.Exit(ctrlBreak(pid))
	}
	os.Exit(m.Run())
}

func ctrlBreak(pid string) int {
	id, err := strconv.ParseUint(pid, 10, 32)
	if err != nil {
		return 2
	}
	// The helper starts detached, so it can attach to the target directly.
	if r, _, err := attachConsole.Call(uintptr(id)); r == 0 {
		fmt.Fprintln(os.Stderr, "attach console:", err)
		return 3
	}
	// Ignore the event in the helper itself.
	setConsoleCtrlHandler.Call(0, 1)
	// The service leads its own process group, so the event reaches only it.
	if err = windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, uint32(id)); err != nil {
		fmt.Fprintln(os.Stderr, "generate console event:", err)
		return 4
	}
	return 0
}

// prepareInterrupt gives the service its own hidden console and process
// group, whether or not the test process has a console. Go delivers
// CTRL_BREAK_EVENT as os.Interrupt, the same path as Ctrl+C interactively.
func prepareInterrupt(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_CONSOLE | windows.CREATE_NEW_PROCESS_GROUP,
		HideWindow:    true,
	}
}

// interrupt requests graceful shutdown through a detached helper process.
func interrupt(cmd *exec.Cmd) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	helper := exec.Command(self, "-test.run=^$")
	helper.Env = append(os.Environ(), "GAM_TEST_CTRL_BREAK="+strconv.Itoa(cmd.Process.Pid))
	helper.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.DETACHED_PROCESS}
	if out, err := helper.CombinedOutput(); err != nil {
		return fmt.Errorf("console interrupt helper: %v: %s", err, out)
	}
	return nil
}
