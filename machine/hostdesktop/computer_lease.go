package hostdesktop

import (
	"context"
	"errors"
	"sync"
)

// The zero lease belongs to the agent at epoch 1. ownerMu also guards the
// surface's cached state and references so an observation and its fence are
// always read or committed together. Takeover never waits on the action gate.
type controlLease struct {
	ownerMu           sync.RWMutex
	owner             string
	controlEpoch      uint64
	observationNeeded bool
	activeCancel      context.CancelFunc
}

func (l *controlLease) ownerLocked() string {
	if l.owner == "" {
		return "agent"
	}
	return l.owner
}

func (l *controlLease) epochLocked() uint64 { return max(1, l.controlEpoch) }

// Each surface keeps its public sentinel errors and text. Ownership takes
// precedence over temporary unavailability, then the observation barrier.
type controlErrors struct {
	manual, observation error
	notManual           string
}

func (l *controlLease) checkLocked(owner string, observe bool, unavailable error, errs controlErrors) error {
	if l.ownerLocked() != owner {
		if owner == "agent" {
			return errs.manual
		}
		return errors.New(errs.notManual)
	}
	if unavailable != nil {
		return unavailable
	}
	if observe && l.observationNeeded {
		return errs.observation
	}
	return nil
}

// ControlOwner reports which operator currently owns input.
func (l *controlLease) ControlOwner() string {
	l.ownerMu.RLock()
	defer l.ownerMu.RUnlock()
	return l.ownerLocked()
}

// transfer commits the new owner even if releasing the old inputs fails.
// No new input can be dispatched until the surface has finished cleanup.
func (l *controlLease) transfer(ctx context.Context, surface, owner string, cleanupLocked func() error, notify func()) error {
	if owner != "agent" && owner != "manual" {
		return errors.New(surface + " control owner must be agent or manual")
	}
	l.ownerMu.Lock()
	if ctx == nil || ctx.Err() != nil {
		l.ownerMu.Unlock()
		return ErrClosed
	}
	if l.ownerLocked() == owner {
		l.ownerMu.Unlock()
		return nil
	}
	l.owner, l.controlEpoch = owner, l.epochLocked()+1
	l.requireObservationLocked(true)
	err := cleanupLocked()
	l.ownerMu.Unlock()
	notify()
	return err
}

func (l *controlLease) requireObservationLocked(cancelActive bool) {
	l.observationNeeded = true
	if cancelActive && l.activeCancel != nil {
		l.activeCancel()
	}
}

func (l *controlLease) acknowledgeLocked(epoch uint64) bool {
	if l.ownerLocked() != "agent" || l.epochLocked() != epoch {
		return false
	}
	l.observationNeeded = false
	return true
}

// Keep the request's deadline and synchronous cancellation through dispatch.
// Closing the desktop also interrupts both the queue and the active operation.
func computerOperation(ctx, lifetime context.Context, gate chan struct{}) (context.Context, func(), error) {
	select {
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	case <-lifetime.Done():
		return nil, nil, ErrClosed
	case <-gate:
	}
	if err := ctx.Err(); err != nil {
		gate <- struct{}{}
		return nil, nil, err
	}
	if lifetime.Err() != nil {
		gate <- struct{}{}
		return nil, nil, ErrClosed
	}
	op, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(lifetime, cancel)
	return op, func() { stop(); cancel(); gate <- struct{}{} }, nil
}
