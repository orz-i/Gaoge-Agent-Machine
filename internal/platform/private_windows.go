package platform

import (
	"fmt"
	"os"
)

// GAM-15 seam: owner-only directories and files on Windows. Privacy means
// the owner is the current user and the DACL grants no other principal
// (SYSTEM and Administrators excepted); creation writes a protected DACL.

// MkdirAllPrivate creates path and any missing parents accessible only to
// the current user. Existing directories are left unchanged.
func MkdirAllPrivate(path string) error {
	return fmt.Errorf("create private directory %s: %w", path, ErrUnsupported)
}

// CheckPrivateDir reports ErrNotPrivate unless path is a private directory.
func CheckPrivateDir(path string) error {
	return fmt.Errorf("check private directory %s: %w", path, ErrUnsupported)
}

// CheckPrivateFile reports ErrNotPrivate unless the open file is a private
// regular file.
func CheckPrivateFile(f *os.File) error {
	return fmt.Errorf("check private file %s: %w", f.Name(), ErrUnsupported)
}
