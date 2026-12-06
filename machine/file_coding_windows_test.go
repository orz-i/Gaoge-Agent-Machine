package machine

import "os"

func openPatchTestReader(name string) (*os.File, error) {
	// Use the existing shared handle opener without taking its optional lock.
	// FILE_SHARE_DELETE permits atomic replacement while this reader is open.
	handle, err := openLockFile(name)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(handle), name), nil
}
