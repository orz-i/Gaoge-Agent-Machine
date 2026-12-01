package main

import (
	"os"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

// inheritedWorkerLock returns the held worker lock handle that
// machine.Operations.Submit passes to the detached worker by explicit handle
// inheritance; its value is in machine.OperationWorkerLockEnv.
func inheritedWorkerLock() (*os.File, error) {
	return machine.InheritedWorkerLock()
}
