package control

import (
	"context"
	"crypto/rand"
)

// Proof accompanies one write. The token identifies the current owner.
type Proof struct {
	Token         string
	ExpectedEpoch uint64
	ObservationID string
}

// Binding validates current permission, target, and any action parameters.
// Return a nonempty opaque identity covering the observed surface, geometry
// and relevant window/reference revisions. It runs under the lease lock, so
// only inspect already available state. No blocking calls or recursive locks.
// On a lock, revocation or mapping change, update the cached state and call
// RequireObservationLocked(true) in the same critical section.
type Binding func() (string, error)

// Dispatch fences one short, synchronous batch under the lease read lock.
// Use it serially inside Apply only. Wait for worker replies, perform slow
// preparation, and check for cancellation between batches outside Dispatch.
type Dispatch func(batch func() error) error

type ticket struct {
	lease   *Lease
	scope   context.Context
	epoch   uint64
	binding Binding
	view    string
}

// Observe serializes a complete, eligible capture with input. Publish the
// captured data only if Observe returns an ID. A superseded capture cannot
// commit, even if the driver ignored cancellation or the binding reverted.
func (l *Lease) Observe(ctx context.Context, token string, binding Binding, capture func(context.Context) error) (string, error) {
	t, err := l.admit(ctx, token, binding, nil)
	if err != nil {
		return "", err
	}
	op, done, err := t.enter(ctx)
	if err != nil {
		return "", err
	}
	defer done()
	if err := capture(op); err != nil {
		return "", err
	}
	id := rand.Text()
	l.Lock()
	err = t.checkLocked(op)
	if err == nil {
		// A write admitted against the previous frame might still be
		// waiting for the gate. It must not execute after this capture.
		l.RequireObservationLocked(true)
		l.strict.observationID, l.strict.binding = id, t.view
		l.observationNeeded = false
	}
	l.Unlock()
	if err != nil {
		return "", err
	}
	l.strict.notify()
	return id, nil
}

// Apply consumes the observation at admission, including on subsequent
// cancellation or failure. Every input batch must go through dispatch. The
// callback must finish all local dispatch work before returning the gate.
func (l *Lease) Apply(ctx context.Context, proof Proof, binding Binding, run func(context.Context, Dispatch) error) error {
	t, err := l.admit(ctx, proof.Token, binding, &proof)
	if err != nil {
		return err
	}
	return t.apply(ctx, run, nil)
}

func (t ticket) apply(ctx context.Context, run func(context.Context, Dispatch) error, beforeRelease func()) error {
	l := t.lease
	op, done, err := t.enter(ctx)
	if err != nil {
		return err
	}
	defer done()
	if beforeRelease != nil {
		defer beforeRelease()
	}
	err = run(op, func(batch func() error) error {
		l.RLock()
		defer l.RUnlock()
		if err := t.checkLocked(op); err != nil {
			return err
		}
		return batch()
	})
	if err != nil {
		return err
	}
	// Success can change the target itself. Only recheck authority here.
	l.RLock()
	defer l.RUnlock()
	return t.currentLocked(op)
}

func (l *Lease) admit(ctx context.Context, token string, binding Binding, proof *Proof) (ticket, error) {
	l.Lock()
	s := l.strict
	var consumed bool
	defer func() {
		l.Unlock()
		if consumed {
			s.notify()
		}
	}()
	if err := s.check(ctx); err != nil {
		return ticket{}, err
	}
	if s.legacyGuest || !s.matches(token) || (proof != nil && proof.ExpectedEpoch != l.EpochLocked()) {
		return ticket{}, ErrControlDenied
	}
	if binding == nil || (proof != nil && (l.observationNeeded || proof.ObservationID != s.observationID)) {
		return ticket{}, ErrStaleObservation
	}
	view, err := binding()
	if err != nil {
		return ticket{}, err
	}
	if proof != nil {
		// A detected mapping change must retire the old ID even if the
		// previous geometry is subsequently restored.
		observed := s.binding
		l.RequireObservationLocked(true)
		consumed = true
		if view != observed {
			return ticket{}, ErrStaleObservation
		}
	} else if view == "" {
		return ticket{}, ErrStaleObservation
	}
	return ticket{l, s.scope, l.EpochLocked(), binding, view}, nil
}

func (t ticket) enter(ctx context.Context) (context.Context, func(), error) {
	op, done, err := Operation(ctx, t.scope, t.lease.strict.Gate, InheritRequest)
	t.lease.RLock()
	defer t.lease.RUnlock()
	if checkErr := t.checkLocked(ctx); checkErr != nil {
		if done != nil {
			done()
		}
		return nil, nil, checkErr
	}
	return op, done, err
}

func (t ticket) checkLocked(ctx context.Context) error {
	if err := t.currentLocked(ctx); err != nil {
		return err
	}
	if t.lease.strict.legacyGuest {
		return nil
	}
	view, err := t.binding()
	if err != nil {
		return err
	}
	if view != t.view {
		return ErrStaleObservation
	}
	return nil
}

func (t ticket) currentLocked(ctx context.Context) error {
	l := t.lease
	if err := l.strict.check(ctx); err != nil {
		return err
	}
	if l.EpochLocked() != t.epoch || l.strict.legacyGuest && t.scope.Err() != nil {
		return ErrControlDenied
	}
	if t.scope.Err() != nil {
		return ErrStaleObservation
	}
	return nil
}
