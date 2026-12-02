package main

import (
	"os"
	"testing"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

// `gam operation-worker` refuses to run without the lock handle that Submit
// passes; the full handoff is covered in machine/operation_windows_test.go.
func TestWindowsOperationWorkerRequiresLock(t *testing.T) {
	t.Setenv(machine.OperationWorkerLockEnv, "")
	if err := os.Unsetenv(machine.OperationWorkerLockEnv); err != nil {
		t.Fatal(err)
	}
	if _, err := inheritedWorkerLock(); err == nil {
		t.Fatal("worker accepted a missing lock handle")
	}
	if err := runOperationWorker([]string{"--state-dir", t.TempDir(), "--id", "op"}); err == nil {
		t.Fatal("worker ran without a lock handle")
	}
}
