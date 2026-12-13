//go:build darwin || linux

package app

import (
	"os"
	"testing"
)

func makeNonPrivate(t *testing.T, path string) {
	t.Helper()
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
}
