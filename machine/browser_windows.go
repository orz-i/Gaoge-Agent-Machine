package machine

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// browserExecutable reports whether the regular file at path may be run.
// Windows has no execute bit; Chrome and Edge are .exe images.
func browserExecutable(path string, info os.FileInfo) bool {
	return strings.EqualFold(filepath.Ext(path), ".exe")
}

// profileBusy reports a profile removal error caused by a late writer or a
// Chromium child process that still holds a file open.
func profileBusy(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_DIR_NOT_EMPTY)
}
