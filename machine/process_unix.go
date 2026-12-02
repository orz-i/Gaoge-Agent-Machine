//go:build darwin || linux

package machine

import (
	"errors"
	"os"
	"sync/atomic"
	"syscall"
)

// processPlatform has no state on Unix: the process group ID is the leader PID.
type processPlatform struct{}

// startTree starts p.cmd as the leader of a new process group.
func (p *preparedProcess) startTree() error {
	p.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return p.cmd.Start()
}

// killTree is exec.Cmd.Cancel: SIGKILL the whole process group. The PTY path
// relies on the same group because the terminal leader starts a new session.
func (p *preparedProcess) killTree() error {
	err := syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	if err == nil {
		p.killDelivered.Store(true)
	}
	return err
}

// observeExit records the exit code and terminating signal. Only a SIGKILL
// after a delivered cancellation counts as Cancelled.
func (*processPlatform) observeExit(state *os.ProcessState, result *ProcessResult, killDelivered *atomic.Bool) error {
	result.ExitCode = state.ExitCode()
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		result.Signal = status.Signal().String()
		result.Cancelled = killDelivered.Load() && status.Signal() == syscall.SIGKILL
	}
	return nil
}
