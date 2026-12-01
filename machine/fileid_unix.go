//go:build darwin || linux

package machine

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// fileIdentity returns an opaque identity ("dev:ino") of the file that info
// was obtained from by os.Stat(path). It changes if path is replaced.
func fileIdentity(path string, info os.FileInfo) (string, error) {
	sys, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return "", errors.New("workspace identity unavailable")
	}
	return fmt.Sprintf("%d:%d", sys.Dev, sys.Ino), nil
}
