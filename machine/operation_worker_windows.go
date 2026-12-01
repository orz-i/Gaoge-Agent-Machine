package machine

import (
	"fmt"
	"os"
	"os/exec"
)

// GAM-17 seam: detached durable Operation worker on Windows
// (DETACHED_PROCESS | CREATE_NEW_PROCESS_GROUP, no inherited console; the
// worker creates its own Job). The cmd/gam side that recovers the inherited
// lock is cmd/gam/operation_worker_windows.go.
//
// startOperationWorker starts cmd ("gam operation-worker --state-dir DIR
// --id ID") detached from the caller so that the held lock stays held by the
// worker after the caller closes its copy.
func startOperationWorker(cmd *exec.Cmd, lock *os.File) error {
	return fmt.Errorf("start operation worker: %w", ErrUnsupportedPlatform)
}

// adoptWorkerLock confirms, in the worker, that the inherited lock is the
// one still held for this reservation and keeps it from the workload.
func adoptWorkerLock(lock *os.File) error {
	return fmt.Errorf("adopt operation worker lock: %w", ErrUnsupportedPlatform)
}
