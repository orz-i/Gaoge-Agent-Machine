package platform

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// ResolveStateDir resolves existing ancestors before any directories are
// created. missing is the number of trailing directories still to create.
func ResolveStateDir(stateDir string) (root string, missing int, err error) {
	if stateDir == "" {
		return "", 0, errors.New("operation state directory required")
	}
	parent, err := filepath.Abs(stateDir)
	if err != nil {
		return "", 0, err
	}
	var components []string
	for {
		resolved, err := filepath.EvalSymlinks(parent)
		if err == nil {
			for i := len(components) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, components[i])
			}
			return resolved, len(components), nil
		}
		next := filepath.Dir(parent)
		if !errors.Is(err, os.ErrNotExist) || next == parent {
			return "", 0, err
		}
		components = append(components, filepath.Base(parent))
		parent = next
	}
}

// PathInsideDir reports whether target equals or is below base, lexically.
func PathInsideDir(base, target string) (bool, error) {
	if !strings.EqualFold(filepath.VolumeName(base), filepath.VolumeName(target)) {
		return false, nil
	}
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false, err
	}
	return filepath.IsLocal(rel), nil
}
