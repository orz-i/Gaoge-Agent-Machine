package machine

import (
	"fmt"
	"os"
)

// GAM-15 seam: file identity on Windows (volume serial number + file ID from
// GetFileInformationByHandle).
//
// fileIdentity returns an opaque, stable identity of the file at path; info
// is the os.Stat result for path. It must change if path is replaced.
func fileIdentity(path string, info os.FileInfo) (string, error) {
	return "", fmt.Errorf("file identity %s: %w", path, ErrUnsupportedPlatform)
}
