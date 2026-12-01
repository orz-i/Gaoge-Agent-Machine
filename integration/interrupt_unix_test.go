//go:build !windows

package integration

import (
	"os"
	"os/exec"
)

func prepareInterrupt(cmd *exec.Cmd) {}

func interrupt(cmd *exec.Cmd) error { return cmd.Process.Signal(os.Interrupt) }
