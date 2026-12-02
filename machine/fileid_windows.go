package machine

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/windows"
)

// GAM-15: file identity on Windows, the volume serial number and 64-bit file
// index from GetFileInformationByHandle (the counterpart of dev:ino).
//
// fileIdentity returns an opaque identity ("volume:index") of the file at
// path; info is the os.Stat result for path. It changes if path is replaced.
func fileIdentity(path string, info os.FileInfo) (identity string, err error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	// Like os.Stat, follow reparse points; backup semantics opens directories.
	h, err := windows.CreateFile(p, windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return "", &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer func() { err = errors.Join(err, windows.CloseHandle(h)) }()
	var d windows.ByHandleFileInformation
	if err = windows.GetFileInformationByHandle(h, &d); err != nil {
		return "", &os.PathError{Op: "file identity", Path: path, Err: err}
	}
	return fmt.Sprintf("%d:%d", d.VolumeSerialNumber, uint64(d.FileIndexHigh)<<32|uint64(d.FileIndexLow)), nil
}
