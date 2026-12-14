package desktop

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/lifecycle"
)

const stopTimeout = 5 * time.Second

// CleanupError identifies an unconfirmed teardown even when an adapter joins
// it with a startup failure and returns no session to the caller.
type CleanupError struct{ Err error }

func (e *CleanupError) Error() string        { return "desktop cleanup failed: " + e.Err.Error() }
func (e *CleanupError) Unwrap() error        { return e.Err }
func (e *CleanupError) Is(target error) bool { return target == ErrOutcomeUnknown }

// Session owns one driver. The gate serializes driver operations. For a
// writable session mu is the lease's own lock, never a second control lock.
type Session struct {
	ctx         context.Context
	cancel      context.CancelCauseFunc
	driver      Driver
	driverDone  <-chan struct{}
	reauthorize func(context.Context) error
	gate        chan struct{}
	stopped     bool // gate held, interrupted sends already confirmed stopped
	lease       *control.Lease
	initial     Binding
	info        v1.DesktopSession

	mu       *sync.RWMutex
	observed *observation
	locked   bool
	revision uint64

	closed   chan struct{}
	closeErr error
}

// New takes ownership of driver even on failure. The service must authorize
// and match before starting it. Use the session lifetime as ctx. Only the
// returned creation receipt carries the initial token.
func New(ctx context.Context, opts Options, driver Driver) (*Session, v1.DesktopSession, error) {
	if driver == nil {
		return nil, v1.DesktopSession{}, v1.ErrCapabilityUnavailable
	}
	s := &Session{driver: driver, driverDone: driver.Done(), gate: opts.Gate, reauthorize: opts.Reauthorize, closed: make(chan struct{})}
	created, err := s.open(ctx, opts)
	if err != nil {
		if s.cancel != nil {
			s.cancel(err)
		}
		return nil, v1.DesktopSession{}, errors.Join(err, s.closeDriver(nil))
	}
	go s.watch()
	return s, created, nil
}

func (s *Session) open(ctx context.Context, opts Options) (v1.DesktopSession, error) {
	opts.Request.Require = copyProfile(opts.Request.Require)
	if err := opts.Discovery.Match(opts.Request); err != nil {
		return v1.DesktopSession{}, err
	}
	expires, err := time.Parse(time.RFC3339, opts.Info.ExpiresAt)
	if err != nil || ctx == nil || s.reauthorize == nil || s.driverDone == nil {
		return v1.DesktopSession{}, errors.New("desktop lifetime, driver completion and policy check required")
	}
	lifetime, release := context.WithDeadline(ctx, expires)
	scope, cancel := context.WithCancelCause(lifetime)
	s.ctx = scope
	s.cancel = func(reason error) {
		cancel(reason)
		release()
	}
	if err := s.prepare(opts); err != nil {
		return v1.DesktopSession{}, err
	}
	if err := s.bind(opts); err != nil {
		return v1.DesktopSession{}, err
	}
	var token string
	if s.lease != nil {
		grant, err := s.lease.InitStrict(s.ctx, control.StrictOptions{
			Gate: s.gate, Stop: s.stop, Notify: opts.Notify,
			AllowPhysical: s.initial.Bound.InputPolicy == v1.DesktopPolicyShared,
		})
		if err != nil {
			return v1.DesktopSession{}, err
		}
		token = grant.Token
	}
	created := s.Info()
	created.Control.Token = token
	if err := opts.Request.ValidateSession(created, opts.Info.MachineID, time.Now()); err != nil {
		return v1.DesktopSession{}, err
	}
	return created, s.live()
}

func (s *Session) prepare(opts Options) error {
	readOnly := opts.Request.Require.InputPolicy == v1.DesktopPolicyReadOnly
	if readOnly && opts.Lease != nil || !readOnly && (s.gate == nil) != (opts.Lease == nil) {
		return control.ErrControlDenied
	}
	if s.gate == nil {
		s.gate = make(chan struct{}, 1)
		s.gate <- struct{}{}
	}
	if cap(s.gate) != 1 || len(s.gate) != 1 {
		return control.ErrControlDenied
	}
	if readOnly {
		s.mu = new(sync.RWMutex)
	} else {
		s.lease = opts.Lease
		if s.lease == nil {
			s.lease = new(control.Lease)
		}
		s.mu = &s.lease.RWMutex
	}
	return nil
}

func copyProfile(p v1.DesktopProfile) v1.DesktopProfile {
	p.Observations = slices.Clone(p.Observations)
	p.Actions = slices.Clone(p.Actions)
	return p
}

// Info is a detached list entry. It never exposes a control token.
func (s *Session) Info() v1.DesktopSession {
	s.mu.RLock()
	defer s.mu.RUnlock()
	info := s.info
	info.Bound = new(copyProfile(*info.Bound))
	info.Displays = slices.Clone(info.Displays)
	info.DesktopLocked = s.locked
	if s.lease == nil {
		info.Control.Mode = v1.DesktopPolicyReadOnly
	} else {
		info.ControlOwner, info.ControlEpoch, info.ObservationNeeded = s.lease.StateLocked()
		info.ObservationNeeded = info.ObservationNeeded || s.observed == nil || s.observed.id == ""
		info.Control.Mode = info.ControlOwner
	}
	return info
}

// Done closes on revocation, driver loss, expiry or explicit close. Call Close
// to wait for teardown and retrieve any cleanup error.
func (s *Session) Done() <-chan struct{} { return s.ctx.Done() }

// Cause retains the first reason for termination, including failures found
// by background revalidation. Close reports teardown errors separately.
func (s *Session) Cause() error { return context.Cause(s.ctx) }

func (s *Session) Close() error {
	s.cancel(lifecycle.ErrClosed)
	<-s.closed
	return s.closeErr
}

func (s *Session) watch() {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	defer s.shutdown()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.driverDone:
			s.cancel(ErrEvidenceLost)
			return
		case <-ticker.C:
			s.checkIdle()
		}
	}
}

func (s *Session) shutdown() {
	s.Invalidate(lifecycle.ErrClosed)
	var drainErr error
	// Host.Close takes this same gate and may already have drained it on
	// parent cancellation. Never hold it while calling the driver closer.
	select {
	case <-s.gate:
		s.gate <- struct{}{}
	case <-s.driverDone:
	case <-time.After(stopTimeout):
		// A stuck worker may require closing its transport to unblock. A
		// forced teardown cannot establish the fate of outstanding input.
		drainErr = errors.Join(control.ErrFrozen, context.DeadlineExceeded)
	}
	s.closeErr = s.closeDriver(drainErr)
	close(s.closed)
}

func (s *Session) closeDriver(drainErr error) error {
	if err := errors.Join(drainErr, s.driver.Close()); err != nil {
		return &CleanupError{Err: err}
	}
	return nil
}
