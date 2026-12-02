package platform

import (
	"errors"
	"io"
	"os"
)

// ReadPrivateFile opens path, verifies the opened regular file is private to
// the current user, and reads from that same handle to avoid a path swap
// between the ACL check and the read.
func ReadPrivateFile(path string) (data []byte, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	if err = CheckPrivateFile(f); err != nil {
		return nil, err
	}
	return io.ReadAll(f)
}
