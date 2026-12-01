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

// NotPrivateError is an ErrNotPrivate that says why, for example
// "grants access to BUILTIN\Users". Unix checks return ErrNotPrivate itself.
type NotPrivateError struct{ Reason string }

func (e *NotPrivateError) Error() string { return ErrNotPrivate.Error() + ": " + e.Reason }

func (e *NotPrivateError) Is(target error) bool { return target == ErrNotPrivate }

// NotPrivateReason returns the reason carried by a NotPrivateError in err,
// or fallback (such as the Unix mode "0700") when there is none.
func NotPrivateReason(err error, fallback string) string {
	var e *NotPrivateError
	if errors.As(err, &e) {
		return e.Reason
	}
	return fallback
}
