//go:build darwin || linux

package machine

import (
	"errors"
	"os"
)

// syncDir persists the entries of directory path (fsync on the directory).
func syncDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	err = f.Sync()
	return errors.Join(err, f.Close())
}
