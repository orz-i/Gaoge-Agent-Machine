//go:build darwin || linux

package platform

import "os"

// MkdirAllPrivate creates path and any missing parents accessible only to
// the current user (0700). Existing directories are left unchanged.
func MkdirAllPrivate(path string) error {
	return os.MkdirAll(path, 0o700)
}

// CheckPrivateDir reports ErrNotPrivate unless path is a directory with no
// group or other permission bits.
func CheckPrivateDir(path string) error {
	info, err := os.Stat(path)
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
