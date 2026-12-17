//go:build darwin || linux

package server

import "os"

func inheritedTestWorkerLock() (*os.File, error) {
	return os.NewFile(3, "operation-lock"), nil
}
