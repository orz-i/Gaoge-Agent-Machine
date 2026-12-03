//go:build linux

package machine

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// applyGuestNoNewPrivs enforces PR_SET_NO_NEW_PRIVS on Linux when requested via
// GuestNoNewPrivsEnv so container runtimes without a host-side security-opt
// flag still prevent privilege escalation inside GAM guest workers.
func applyGuestNoNewPrivs() error {
	if os.Getenv(GuestNoNewPrivsEnv) != "1" {
		return nil
	}
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("set PR_SET_NO_NEW_PRIVS: %w", err)
	}
	return nil
}
