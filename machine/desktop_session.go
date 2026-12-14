package machine

import (
	"context"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/desktop"
)

// StrictDesktopSession is an HTTP-only negotiated desktop. Host adapters use
// the same types directly from machine/internal/desktop to avoid an import cycle.
type (
	StrictDesktopSession  = desktop.Session
	StrictDesktopOptions  = desktop.Options
	StrictDesktopDriver   = desktop.Driver
	StrictDesktopBinding  = desktop.Binding
	StrictDesktopTarget   = desktop.Target
	StrictDesktopDispatch = desktop.Dispatch
	StrictDesktopReceipt  = desktop.Receipt
	DesktopCleanupError   = desktop.CleanupError
)

var (
	ErrDesktopControlDenied    = control.ErrControlDenied
	ErrDesktopStaleObservation = control.ErrStaleObservation
	ErrDesktopFrozen           = control.ErrFrozen
	ErrDesktopEvidenceLost     = desktop.ErrEvidenceLost
	ErrStrictDesktopLocked     = desktop.ErrLocked
	ErrDesktopOutcomeUnknown   = desktop.ErrOutcomeUnknown
	ErrDesktopNotDelivered     = desktop.ErrNotDelivered
)

// NewStrictDesktopSession assumes ownership of driver, including on failure.
func NewStrictDesktopSession(ctx context.Context, opts StrictDesktopOptions, driver StrictDesktopDriver) (*StrictDesktopSession, v1.DesktopSession, error) {
	return desktop.New(ctx, opts, driver)
}
