//go:build darwin || linux

package machine

import (
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

// operationWorkerSupported reports whether Submit can start a worker here.
func operationWorkerSupported() error { return nil }

// startOperationWorker starts the detached worker in a new session. The held
// worker lock is inherited as descriptor 3 and keeps the reservation live.
func startOperationWorker(cmd *exec.Cmd, lock *os.File) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.ExtraFiles = []*os.File{lock}
	return cmd.Start()
}

// adoptWorkerLock confirms, in the worker, that the inherited descriptor
// still holds the lock and keeps it from the workload's processes.
func adoptWorkerLock(lock *os.File) error {
	unix.CloseOnExec(int(lock.Fd()))
	return unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB)
}
