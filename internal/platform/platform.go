// Package platform holds host primitives shared by the machine package and
// the gam CLI whose implementation differs per operating system.
package platform

import "errors"

var (
	// ErrUnsupported reports a host primitive not yet implemented on this
	// operating system. machine.ErrUnsupportedPlatform is the same value.
	ErrUnsupported = errors.New("not supported on this platform yet")
	// ErrNotPrivate reports a file or directory accessible to other users.
	ErrNotPrivate = errors.New("not private to the current user")
)
