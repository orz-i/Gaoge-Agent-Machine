package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

// Token privacy (GAM-15) and the worker lock handoff (GAM-17) must fail
// explicitly until they are implemented on Windows.
func TestWindowsSeamsUnsupported(t *testing.T) {
	p := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(p, []byte(strings.Repeat("a", 64)), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readServiceToken(p); !errors.Is(err, machine.ErrUnsupportedPlatform) {
		t.Errorf("readServiceToken: got %v", err)
	}
	if _, err := inheritedWorkerLock(); !errors.Is(err, machine.ErrUnsupportedPlatform) {
		t.Errorf("inheritedWorkerLock: got %v", err)
	}
}
