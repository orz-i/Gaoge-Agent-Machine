package machine

import (
	"fmt"
	"os"
)

// GAM-15 seam: exclusive file locks on Windows (LockFileEx / UnlockFileEx).
//
// lockFile opens file (creating it) and blocks until it holds an exclusive
// lock. Closing the returned file releases the lock.
func lockFile(file string) (*os.File, error) {
	return nil, fmt.Errorf("lock %s: %w", file, ErrUnsupportedPlatform)
}

// tryLockFile is lockFile without waiting; it must return an error matching
// errLockHeld when another handle holds the lock.
func tryLockFile(file string) (*os.File, error) {
	return nil, fmt.Errorf("lock %s: %w", file, ErrUnsupportedPlatform)
}
