//go:build !windows

package android

import (
	"context"
	"os/exec"
)

func newCommand(ctx context.Context, executable string, args []string) *exec.Cmd {
	return exec.CommandContext(ctx, executable, args...)
}

func processGoneError(error) bool { return false }
