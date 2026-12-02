//go:build darwin || linux

package machine

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

// operationWorkerSupported reports whether Submit can start a worker here.
func operationWorkerSupported() error { return nil }

// operationDirName is the directory name of an operation in the store.
func operationDirName(id string) string { return id }

// workerLockFile is the worker lock of a published operation. On Unix it
// lives in the operation directory.
func workerLockFile(root, id string) string { return filepath.Join(root, id, "worker.lock") }

// stagedWorkerLockFile is the lock Submit takes before publication: inside
// the staged directory, which the rename then publishes with the lock held.
func stagedWorkerLockFile(_, stage, _ string) string { return filepath.Join(stage, "worker.lock") }

// lockReservation locks Submit's fresh staged lock file.
func lockReservation(file string) (*os.File, error) { return lockFile(file) }

// startOperationWorker starts the detached worker in a new session. The held
// worker lock is inherited as descriptor 3 and keeps the reservation live.
func startOperationWorker(cmd *exec.Cmd, lock *os.File, _, _, _ string) error {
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

// replaceFile atomically replaces newname with oldname.
func replaceFile(oldname, newname string) error { return os.Rename(oldname, newname) }

func readFileShared(file string) ([]byte, error) { return os.ReadFile(file) }
