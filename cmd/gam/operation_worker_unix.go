//go:build darwin || linux

package main

import "os"

// inheritedWorkerLock returns the held worker lock passed by
// machine.Operations.Submit as descriptor 3.
func inheritedWorkerLock() (*os.File, error) {
	return os.NewFile(3, "operation-lock"), nil
}
