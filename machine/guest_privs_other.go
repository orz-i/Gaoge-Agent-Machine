//go:build !linux

package machine

func applyGuestNoNewPrivs() error {
	return nil
}
