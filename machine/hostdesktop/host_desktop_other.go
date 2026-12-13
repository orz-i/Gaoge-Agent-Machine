//go:build !windows

package hostdesktop

import "context"

func HostDesktopAvailable() bool { return false }

func StartHostDesktop(context.Context, HostDesktopOptions) (*HostDesktop, error) {
	return nil, ErrHostDesktopUnsupported
}
