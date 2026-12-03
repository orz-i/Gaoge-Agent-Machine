//go:build linux

package machine

import (
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// applyGuestNoNewPrivs enforces PR_SET_NO_NEW_PRIVS across every OS thread in
// the Linux GAM guest worker when requested via GuestNoNewPrivsEnv. Using
// AllThreadsSyscall6 guarantees that goroutine migration between OS threads
// cannot spawn a workload process without NoNewPrivs set.
func applyGuestNoNewPrivs() error {
	if os.Getenv(GuestNoNewPrivsEnv) != "1" {
		return nil
	}
	_, _, errno := syscall.AllThreadsSyscall6(unix.SYS_PRCTL, unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0, 0)
	if errno != 0 {
		return fmt.Errorf("set PR_SET_NO_NEW_PRIVS: %w", errno)
	}
	return nil
}
