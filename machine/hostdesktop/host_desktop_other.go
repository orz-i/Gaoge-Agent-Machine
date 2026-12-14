//go:build !windows && !darwin

package hostdesktop

import "context"

func HostDesktopAvailable() bool { return false }

func nativeStrictPlatform() *strictPlatform { return nil }

func StartHostDesktop(context.Context, HostDesktopOptions) (*HostDesktop, error) {
	return nil, ErrHostDesktopUnsupported
}
