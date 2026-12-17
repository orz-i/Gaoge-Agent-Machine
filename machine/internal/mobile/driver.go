// Package mobile implements negotiated Android mobile sessions.
package mobile

import (
	"context"
	"errors"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
)

var (
	ErrLocked              = v1.ErrMobileLocked
	ErrSecureWindowBlocked = v1.ErrSecureWindowBlocked
	ErrOrientationChanged  = v1.ErrOrientationChanged
	ErrOutcomeUnknown      = errors.New(v1.CodeOutcomeUnknown)
	ErrNotDelivered        = errors.New(v1.DesktopDeliveryNotDelivered)
	ErrEvidenceLost        = errors.New("mobile runtime evidence lost")
)

// CleanupError identifies a teardown failure. It also preserves the mobile
// outcome boundary when a startup error and an unconfirmed cleanup join.
type CleanupError struct{ Err error }

func (e *CleanupError) Error() string { return "mobile cleanup failed: " + e.Err.Error() }
func (e *CleanupError) Unwrap() error { return e.Err }
func (e *CleanupError) Is(target error) bool {
	return target == ErrOutcomeUnknown
}

type Options struct {
	Info        v1.ComputerSession
	Request     v1.MobileStrictCreate
	Discovery   v1.MobileDiscovery
	Reauthorize func(context.Context) error
}

type Binding struct {
	MachineID      string
	Instance       string
	IsolationID    string
	SharedChannels []string
	View           string
	ActivePackage  string
	Locked         bool
	Bound          v1.MobileProfile
	Display        v1.MobileDisplay
}

type Target struct {
	WindowID    string
	Ref         string
	Action      v1.MobileActionSpec
	PackageName string
}

type Dispatch = control.Dispatch

type Receipt struct {
	EffectReadBack bool
	ActivePackage  string
}

type Driver interface {
	Binding(context.Context, Target) (Binding, error)
	Screenshot(context.Context) (v1.MobileScreenshotResult, error)
	Snapshot(context.Context, v1.DesktopElementQuery) (v1.MobileSnapshot, error)
	Execute(context.Context, v1.MobileStrictAction, Dispatch) (Receipt, error)
	Stop(context.Context) error
	Done() <-chan struct{}
	Close() error
}
