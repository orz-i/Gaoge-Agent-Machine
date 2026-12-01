package integration

import (
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
)

// prepareInterrupt starts the service in its own console process group so a
// CTRL_BREAK_EVENT reaches only the service. Go delivers it as os.Interrupt,
// the same path as Ctrl+C in an interactive console.
func prepareInterrupt(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP}
}

// interrupt requests graceful shutdown. Windows cannot signal another
// process; the console control event requires a shared console.
func interrupt(cmd *exec.Cmd) error {
	return windows.GenerateConsoleCtrlEvent(windows.CTRL_BREAK_EVENT, uint32(cmd.Process.Pid))
}
