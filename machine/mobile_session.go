package machine

import (
	"context"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/mobile"
)

// StrictMobileSession is an HTTP-only negotiated mobile session. Host
// adapters use the internal package directly to avoid an import cycle.
type (
	StrictMobileSession  = mobile.Session
	StrictMobileOptions  = mobile.Options
	StrictMobileDriver   = mobile.Driver
	StrictMobileBinding  = mobile.Binding
	StrictMobileTarget   = mobile.Target
	StrictMobileDispatch = mobile.Dispatch
	StrictMobileReceipt  = mobile.Receipt
	MobileCleanupError   = mobile.CleanupError
)

var (
	ErrMobileControlDenied    = control.ErrControlDenied
	ErrMobileStaleObservation = control.ErrStaleObservation
	ErrMobileFrozen           = control.ErrFrozen
	ErrMobileEvidenceLost     = mobile.ErrEvidenceLost
	ErrStrictMobileLocked     = mobile.ErrLocked
	ErrMobileSecureWindow     = mobile.ErrSecureWindowBlocked
	ErrMobileOrientation      = mobile.ErrOrientationChanged
	ErrMobileOutcomeUnknown   = mobile.ErrOutcomeUnknown
	ErrMobileNotDelivered     = mobile.ErrNotDelivered
)

// NewStrictMobileSession assumes ownership of driver, including on failure.
func NewStrictMobileSession(ctx context.Context, opts StrictMobileOptions, driver StrictMobileDriver) (*StrictMobileSession, v1.MobileSession, error) {
	return mobile.New(ctx, opts, driver)
}
