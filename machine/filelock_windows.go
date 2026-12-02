package machine

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// GAM-15: exclusive file locks on Windows (LockFileEx). The lock covers the
// whole file and belongs to the handle, so two handles conflict even within
// one process, as with flock on two open file descriptions. The handle is
// not inheritable, the equivalent of close-on-exec. Closing the returned
// file releases the lock.

// lockFile opens file (creating it) and blocks until it holds an exclusive
// lock. Closing the returned file releases the lock.
func lockFile(file string) (*os.File, error) {
	return lockFileEx(file, windows.LOCKFILE_EXCLUSIVE_LOCK)
}

// tryLockFile is lockFile without waiting; it returns errLockHeld when
// another handle holds the lock.
func tryLockFile(file string) (*os.File, error) {
	f, err := lockFileEx(file, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY)
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return nil, errors.Join(errLockHeld, err)
	}
	return f, err
}

func lockFileEx(file string, flags uint32) (*os.File, error) {
	h, err := openLockFile(file)
	if err != nil {
		return nil, err
	}
	if err = windows.LockFileEx(h, flags, 0, ^uint32(0), ^uint32(0), new(windows.Overlapped)); err != nil {
		return nil, &os.PathError{Op: "lock", Path: file, Err: errors.Join(err, windows.CloseHandle(h))}
	}
	return os.NewFile(uintptr(h), file), nil
}

// openLockFile opens (creating) a lock file without locking it.
func openLockFile(file string) (windows.Handle, error) {
	p, err := windows.UTF16PtrFromString(file)
	if err != nil {
		return 0, err
	}
	// FILE_SHARE_DELETE lets a held lock file be removed, as on Unix. A nil
	// SECURITY_ATTRIBUTES makes the handle non-inheritable.
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_ALWAYS, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return 0, &os.PathError{Op: "open", Path: file, Err: err}
	}
	return h, nil
}
