package control

import (
	"context"
	"errors"
	"sync"

	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/lifecycle"
)

// Lease guards input ownership and the surface's cached state and references
// so an observation and its fence are always read or committed together.
// The zero value belongs to the agent at epoch 1.
type Lease struct {
	sync.RWMutex
	owner             string
	controlEpoch      uint64
	observationNeeded bool
	activeCancel      context.CancelFunc
}

func (l *Lease) OwnerLocked() string {
	if l.owner == "" {
		return "agent"
	}
	return l.owner
}

func (l *Lease) EpochLocked() uint64 { return max(1, l.controlEpoch) }

func (l *Lease) StateLocked() (string, uint64, bool) {
	return l.OwnerLocked(), l.EpochLocked(), l.observationNeeded
}

// Errors preserves each surface's public sentinel errors and messages.
type Errors struct {
	Manual, Observation error
	NotManual           string
}

// CheckLocked gives ownership precedence over temporary unavailability,
// then checks the observation barrier.
func (l *Lease) CheckLocked(owner string, observe bool, unavailable error, errs Errors) error {
	if l.OwnerLocked() != owner {
		if owner == "agent" {
			return errs.Manual
		}
		return errors.New(errs.NotManual)
	}
	if unavailable != nil {
		return unavailable
	}
	if observe && l.observationNeeded {
		return errs.Observation
	}
	return nil
}

func (l *Lease) Owner() string {
	l.RLock()
	defer l.RUnlock()
	return l.OwnerLocked()
}

// Transfer commits the new owner even if releasing the old inputs fails.
// Takeover never waits on the action gate. Hold the lease through cleanup
// so no new input can be dispatched before the old inputs are released.
func (l *Lease) Transfer(ctx context.Context, surface, owner string, cleanupLocked func() error, notify func()) error {
	if owner != "agent" && owner != "manual" {
		return errors.New(surface + " control owner must be agent or manual")
	}
	l.Lock()
	if ctx == nil || ctx.Err() != nil {
		l.Unlock()
		return lifecycle.ErrClosed
	}
	if l.OwnerLocked() == owner {
		l.Unlock()
		return nil
	}
	l.owner, l.controlEpoch = owner, l.EpochLocked()+1
	l.RequireObservationLocked(true)
	err := cleanupLocked()
	l.Unlock()
	notify()
	return err
}

func (l *Lease) SetActiveLocked(cancel context.CancelFunc) {
	l.activeCancel = cancel
}

func (l *Lease) CancelActiveLocked() {
	if l.activeCancel != nil {
		l.activeCancel()
	}
}

func (l *Lease) RequireObservationLocked(cancelActive bool) {
	l.observationNeeded = true
	if cancelActive {
		l.CancelActiveLocked()
	}
}

func (l *Lease) AcknowledgeLocked(epoch uint64) bool {
	if l.OwnerLocked() != "agent" || l.EpochLocked() != epoch {
		return false
	}
	l.observationNeeded = false
	return true
}

// OperationParent selects which context supplies values, deadlines and
// synchronous cancellation once the operation holds the gate.
type OperationParent int

const (
	InheritRequest  OperationParent = iota // Desktop input must see the caller's deadline.
	InheritLifetime                        // Browser operations need the surface's CDP executor.
)

// Operation lets either the caller or the surface interrupt the wait and the work.
func Operation(ctx, lifetime context.Context, gate chan struct{}, inherit OperationParent) (context.Context, func(), error) {
	select {
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	case <-lifetime.Done():
		return nil, nil, lifecycle.ErrClosed
	case <-gate:
	}
	if err := ctx.Err(); err != nil {
		gate <- struct{}{}
		return nil, nil, err
	}
	if lifetime.Err() != nil {
		gate <- struct{}{}
		return nil, nil, lifecycle.ErrClosed
	}
	parent, other := ctx, lifetime
	if inherit == InheritLifetime {
		parent, other = lifetime, ctx
	}
	op, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(other, cancel)
	return op, func() { stop(); cancel(); gate <- struct{}{} }, nil
}
