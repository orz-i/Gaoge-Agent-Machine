package main

import (
	"fmt"
	"os"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

// GAM-17 seam: recover, in `gam operation-worker`, the held worker lock that
// machine/operation_worker_windows.go passes to the detached worker.
func inheritedWorkerLock() (*os.File, error) {
	return nil, fmt.Errorf("operation worker lock: %w", machine.ErrUnsupportedPlatform)
}
