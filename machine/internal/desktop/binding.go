package desktop

import (
	"context"
	"errors"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/lifecycle"
)

func (s *Session) live() error {
	select {
	case <-s.driverDone:
		return lifecycle.ErrClosed
	case <-s.ctx.Done():
		return lifecycle.ErrClosed
	default:
		return nil
	}
}

func (s *Session) authorize(ctx context.Context) error {
	if err := s.live(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.reauthorize(ctx); err != nil {
		if ctx.Err() == nil || !errors.Is(err, ctx.Err()) {
			return s.lost(err)
		}
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.live()
}

func (s *Session) lost(err error) error {
	err = errors.Join(ErrEvidenceLost, err)
	s.cancel(err)
	return err
}

func (s *Session) bind(opts Options) error {
	op, done, err := control.Operation(s.ctx, s.ctx, s.gate, control.InheritRequest)
	if err != nil {
		return err
	}
	defer done()
	if err := s.authorize(op); err != nil {
		return err
	}
	b, err := s.driver.Binding(op, Target{})
	if err != nil {
		return err
	}
	private := opts.Request.Require.InputPolicy == v1.DesktopPolicyIsolated
	if b.Instance == "" || b.View == "" || b.MachineID != opts.Info.MachineID || (b.IsolationID != "") != private {
		return errors.Join(v1.ErrCapabilityUnavailable, ErrEvidenceLost)
	}
	b.Bound = copyProfile(b.Bound)
	s.initial = b
	s.info = v1.DesktopSession{
		ComputerSession: opts.Info, Bound: &s.initial.Bound,
		DisplayID: b.Display.ID, Displays: []v1.DesktopDisplay{b.Display},
		Width: b.Display.Width, Height: b.Display.Height,
	}
	if err := opts.Discovery.ValidateBound(opts.Request, s.info); err != nil {
		return errors.Join(v1.ErrCapabilityUnavailable, err)
	}
	return s.authorize(op)
}

func (s *Session) matches(b Binding) bool {
	fixed := s.initial
	return b.Instance == fixed.Instance && b.MachineID == fixed.MachineID && b.IsolationID == fixed.IsolationID &&
		b.View != "" && b.Display == fixed.Display && b.Bound.Covers(fixed.Bound) && fixed.Bound.Covers(b.Bound)
}

// check runs on the gate, outside the lease. Call it again before every batch
// and after a capture. A lock always retires the old observation.
func (s *Session) check(ctx context.Context, target Target) (string, error) {
	if err := s.authorize(ctx); err != nil {
		return "", err
	}
	b, err := s.driver.Binding(ctx, target)
	if err != nil {
		return "", s.bindingError(ctx, err)
	}
	if !s.matches(b) {
		s.Invalidate(ErrEvidenceLost)
		return "", errors.Join(v1.ErrCapabilityUnavailable, ErrEvidenceLost)
	}
	// The live check can block on a worker. Permission might have changed
	// during that round trip, including just before a dispatch or publication.
	return b.View, s.authorize(ctx)
}

func (s *Session) bindingError(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, ErrEvidenceLost), errors.Is(err, lifecycle.ErrClosed):
		s.cancel(err)
	case errors.Is(err, ErrLocked), errors.Is(err, v1.ErrElementStale), errors.Is(err, control.ErrStaleObservation):
		s.Invalidate(err)
	case ctx.Err() == nil || !errors.Is(err, ctx.Err()):
		return s.lost(err)
	}
	return err
}

// Invalidate can be called by a driver event source without taking the gate.
// A permanent loss cancels the session. A stale view or lock retires all
// references and interrupts queued and active input, even across an ABA change.
func (s *Session) Invalidate(reason error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.InvalidateLocked(reason)
}

// InvalidateLocked is for a host updating its cache under the shared lease.
func (s *Session) InvalidateLocked(reason error) {
	s.revision++
	s.observed = nil
	if s.lease != nil {
		s.lease.RequireObservationLocked(true)
	}
	switch {
	case errors.Is(reason, ErrEvidenceLost), errors.Is(reason, lifecycle.ErrClosed):
		s.cancel(reason)
	case errors.Is(reason, ErrLocked):
		s.locked = true
	case errors.Is(reason, v1.ErrElementStale), errors.Is(reason, control.ErrStaleObservation):
	default:
		s.cancel(errors.Join(ErrEvidenceLost, reason))
	}
}

// Check revalidates a live binding, for example immediately before registration.
func (s *Session) Check(ctx context.Context) error {
	op, done, err := control.Operation(ctx, s.ctx, s.gate, control.InheritRequest)
	if err != nil {
		return err
	}
	defer done()
	return s.refresh(op)
}

func (s *Session) refresh(ctx context.Context) error {
	s.mu.RLock()
	revision := s.revision
	s.mu.RUnlock()
	view, err := s.check(ctx, Target{})
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if revision != s.revision {
		return control.ErrStaleObservation
	}
	// A physical takeover can leave no remote token to observe with. Once
	// the driver proves unlock, permit an authorized manual reclaim.
	s.locked = false
	if s.observed != nil && s.observed.view != view {
		s.InvalidateLocked(control.ErrStaleObservation)
	}
	return nil
}

func (s *Session) checkIdle() {
	ctx, cancel := context.WithTimeout(s.ctx, stopTimeout)
	defer cancel()
	select {
	case <-s.gate:
		defer func() { s.gate <- struct{}{} }()
		if err := s.refresh(ctx); err != nil && errors.Is(err, context.DeadlineExceeded) {
			s.cancel(err)
		}
	default:
		// Revoke while a slow worker is in flight, without joining its queue.
		if err := s.authorize(ctx); err != nil {
			s.cancel(err)
		}
	}
}
