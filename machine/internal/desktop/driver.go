// Package desktop implements negotiated, HTTP-only desktop sessions.
package desktop

import (
	"context"
	"errors"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
)

var (
	ErrLocked         = errors.New(v1.CodeDesktopLocked)
	ErrOutcomeUnknown = errors.New(v1.CodeOutcomeUnknown)
	ErrNotDelivered   = errors.New(v1.DesktopDeliveryNotDelivered)
	ErrEvidenceLost   = errors.New("desktop runtime evidence lost")
)

// Options comes from the admitting service. Reauthorize must be repeatable,
// concurrency safe and independent of the opening HTTP request and server
// admission lock. It checks the policy for this machine, instance and use.
type Options struct {
	Info        v1.ComputerSession
	Request     v1.DesktopStrictCreate
	Discovery   v1.DesktopDiscovery
	Reauthorize func(context.Context) error

	// A host passes its existing gate, lease (writable only) and event hook.
	// Leave these nil for a driver without existing control infrastructure.
	Gate   chan struct{}
	Lease  *control.Lease
	Notify func()
}

// Binding describes verified live resources. Instance pins the machine run,
// login or worker process and actual display source, including replacements
// that reuse an ID. IsolationID pins the private display and input domain.
// View is a revision of the observed targets, including focus, window and
// reference identities. It must compare across requests, even with different
// Target arguments. Never derive these values from the client's requirement.
type Binding struct {
	MachineID   string
	Instance    string
	IsolationID string
	View        string
	Bound       v1.DesktopProfile
	Display     v1.DesktopDisplay
}

// Target asks Binding to additionally prove native ownership and eligibility
// of the exact window, element or focused input destination before use.
type Target struct {
	WindowID string
	Ref      string
	Action   v1.DesktopActionSpec
	X, Y     int // frame pixels for a click
}

// Dispatch fences one short, synchronous send. Call serially within Execute.
// Wait for each worker reply outside this callback, before the next send.
type Dispatch = control.Dispatch

// Receipt defaults to unverified. Set EffectReadBack only after checking the
// requested effect on the actual target. A worker acknowledgement is insufficient.
type Receipt struct {
	EffectReadBack bool
}

// Driver owns one resource. The session serializes Binding, reads, Execute
// and Stop on the operation gate, with the lease unlocked. Binding may do I/O
// and runs inside Execute before each dispatch. Do not retain command locks
// across Dispatch or acquire the gate a second time. Invalidate stale native
// references before reporting a target change. On driver loss or a drain
// timeout, Close must be safe to call while a canceled operation unwinds.
// Return ErrLocked for a recoverable lock, v1.ErrElementStale for a lost
// target and ErrEvidenceLost for lost permission or provenance. The driver
// must discard stale native references and never change displays or targets.
//
// Reads return the actual dimensions and display ID, with no control or
// observation fields. The session scopes refs to each tree and passes the
// original native refs back to Binding and Execute. Execute receives no
// control token. Send every batch through Dispatch and await
// completion or report an error. Stop confirms quiescence and releases held
// inputs, including after interrupted sends. It must be idempotent and bounded.
// Done signals permanent loss of the resource. Close runs outside the gate,
// releases any remaining inputs and tears down only this session's resources.
type Driver interface {
	Binding(context.Context, Target) (Binding, error)
	Screenshot(context.Context) (v1.DesktopScreenshotResult, error)
	Snapshot(context.Context, v1.DesktopElementQuery) (v1.DesktopSnapshot, error)
	Execute(context.Context, v1.DesktopStrictAction, Dispatch) (Receipt, error)
	Stop(context.Context) error
	Done() <-chan struct{}
	Close() error
}
