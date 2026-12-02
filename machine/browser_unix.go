//go:build darwin || linux

package machine

import (
	"errors"
	"os"
	"syscall"
)

// browserExecutable reports whether the regular file at path may be run.
func browserExecutable(path string, info os.FileInfo) bool {
	return info.Mode().Perm()&0o111 != 0
}

// profileBusy reports a profile removal error caused by a late writer.
func profileBusy(err error) bool {
	return errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.EBUSY)
}

// browserProcess is empty: chromedp ends the browser with its parent on
// Linux (Pdeathsig), and macOS keeps its existing behavior.
type browserProcess struct{}

func bindBrowserProcess(*os.Process) (browserProcess, error) { return browserProcess{}, nil }

func (browserProcess) close() error { return nil }
