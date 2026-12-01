package machine

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// GAM-15: os.File.Sync on a directory opened by os.Open fails with access
// denied on Windows, because FlushFileBuffers needs write access. Open the
// directory for writing with backup semantics instead. Unix needs no write
// access to fsync a directory, so a directory the user may not write (an
// existing ancestor of the state directory) is only checked to exist; NTFS
// journals directory metadata.
//
// syncDir persists the entries of directory path.
func syncDir(path string) error {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		_, err = os.Stat(path)
		return err
	}
	if err != nil {
		return &os.PathError{Op: "open", Path: path, Err: err}
	}
	if err = windows.FlushFileBuffers(h); err != nil {
		err = &os.PathError{Op: "sync", Path: path, Err: err}
	}
	return errors.Join(err, windows.CloseHandle(h))
}
