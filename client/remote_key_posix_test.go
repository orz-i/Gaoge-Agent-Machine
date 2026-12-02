//go:build darwin || linux

package client

import (
	"os"
	"testing"
)

func makeNonPrivateTLSKey(t *testing.T, path string) {
	t.Helper()
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
}
