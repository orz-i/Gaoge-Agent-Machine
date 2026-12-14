//go:build darwin || linux

package desktopauth

import (
	"os"
	"syscall"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

func openPolicyFile(path string) (*os.File, error) {
	// A FIFO in place of the file must not stall a live authorization check.
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}

func checkPolicyIdentity(_ *os.File, opened, parent os.FileInfo) error {
	file, fileOK := opened.Sys().(*syscall.Stat_t)
	dir, dirOK := parent.Sys().(*syscall.Stat_t)
	if !fileOK || !dirOK || int(file.Uid) != os.Geteuid() || dir.Uid != file.Uid {
		return platform.ErrNotPrivate
	}
	if file.Nlink != 1 {
		return errLinked
	}
	return nil
}
