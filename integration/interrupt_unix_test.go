//go:build !windows

package integration

import (
	"os"
	"os/exec"
)

// prepareInterrupt configures a service command so interrupt can reach it.
func prepareInterrupt(cmd *exec.Cmd) {}

// interrupt requests graceful service shutdown.
func interrupt(cmd *exec.Cmd) error { return cmd.Process.Signal(os.Interrupt) }
