//go:build windows

package server

import (
	"os"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

func inheritedTestWorkerLock() (*os.File, error) {
	return machine.InheritedWorkerLock()
}
