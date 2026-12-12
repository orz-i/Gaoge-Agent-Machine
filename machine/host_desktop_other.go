//go:build !windows

package machine

import "context"

func HostDesktopAvailable() bool { return false }

func StartHostDesktop(context.Context, HostDesktopOptions) (*HostDesktop, error) {
	return nil, ErrHostDesktopUnsupported
}
