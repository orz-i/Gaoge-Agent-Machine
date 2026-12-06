//go:build darwin || linux

package machine

import "os"

func openPatchTestReader(name string) (*os.File, error) { return os.Open(name) }
