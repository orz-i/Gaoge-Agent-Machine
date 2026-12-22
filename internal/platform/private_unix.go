//go:build darwin || linux

package platform

import (
	"os"
	"syscall"
)

// CreatePrivateFile exclusively creates a file private to the current user,
// even when its parent directory is shared.
func CreatePrivateFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
}

func replacePrivateFile(tmp, path string) error { return os.Rename(tmp, path) }

func openPrivateFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}

// MkdirAllPrivate creates path and any missing parents accessible only to
// the current user (0700). Existing directories are left unchanged.
func MkdirAllPrivate(path string) error {
	return os.MkdirAll(path, 0o700)
}

// CheckPrivateDir reports ErrNotPrivate unless path is a directory with no
// group or other permission bits.
func CheckPrivateDir(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return ErrNotPrivate
	}
	return nil
}

// CheckPrivateFile reports ErrNotPrivate unless the open file is a regular
// file with no group or other permission bits.
func CheckPrivateFile(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 {
		return ErrNotPrivate
	}
	return nil
}
