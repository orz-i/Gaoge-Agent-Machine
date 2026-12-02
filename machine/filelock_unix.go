//go:build darwin || linux

package machine

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// lockFile opens file (creating it 0600) and blocks until it holds an
// exclusive lock. Closing the returned file releases the lock.
func lockFile(file string) (*os.File, error) {
	return flockFile(file, unix.LOCK_EX)
}

// tryLockFile is lockFile without waiting; it returns errLockHeld when
// another open file description holds the lock.
func tryLockFile(file string) (*os.File, error) {
	f, err := flockFile(file, unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
		return nil, errors.Join(errLockHeld, err)
	}
	return f, err
}

func flockFile(file string, flags int) (*os.File, error) {
	f, err := os.OpenFile(file, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err = unix.Flock(int(f.Fd()), flags); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f, nil
}
