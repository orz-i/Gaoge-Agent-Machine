package main

import (
	"errors"
	"testing"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

// The worker lock handoff (GAM-17) must fail explicitly until it is
// implemented on Windows.
func TestWindowsSeamsUnsupported(t *testing.T) {
	if _, err := inheritedWorkerLock(); !errors.Is(err, machine.ErrUnsupportedPlatform) {
		t.Errorf("inheritedWorkerLock: got %v", err)
	}
}
