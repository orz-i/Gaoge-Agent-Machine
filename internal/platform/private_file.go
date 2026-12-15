package platform

import (
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
)

// WritePrivateFile syncs a new owner-only file before atomically replacing path.
// On Windows the protected DACL is applied before any data is written.
func WritePrivateFile(path string, data []byte) (err error) {
	path, err = filepath.Abs(path)
	if err != nil {
		return err
	}
	parent := filepath.Dir(path)
	if err := MkdirAllPrivate(parent); err != nil {
		return err
	}
	tmp := filepath.Join(parent, ".gam-private-"+rand.Text())
	f, err := CreatePrivateFile(tmp)
	if err != nil {
		return err
	}
	defer func() {
		if cleanupErr := os.Remove(tmp); !errors.Is(cleanupErr, os.ErrNotExist) {
			err = errors.Join(err, cleanupErr)
		}
	}()
	err = CheckPrivateFile(f)
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return replacePrivateFile(tmp, path)
}

// ReadPrivateFile opens path, verifies the opened regular file is private to
// the current user, and reads from that same handle to avoid a path swap
// between the ACL check and the read.
func ReadPrivateFile(path string) (data []byte, err error) {
	f, err := openPrivateFile(path)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	if err = CheckPrivateFile(f); err != nil {
		return nil, err
	}
	return io.ReadAll(f)
}
