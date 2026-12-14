package control

import (
	"context"
	"errors"
	"time"
)

const LegacyStopTimeout = 5 * time.Second

// InitLegacyGuest binds the original token-only protocol to the same operation
// gate, revocable scope and stop barrier as a negotiated desktop. Only this
// protocol allows listing a token and reclaiming either mode without a proof.
func (l *Lease) InitLegacyGuest(lifetime context.Context, gate chan struct{}, stop func(context.Context) error, token string) error {
	if token == "" {
		return ErrControlDenied
	}
	_, err := l.initDesktop(lifetime, StrictOptions{Gate: gate, Stop: stop}, token)
	return err
}

// GuestControlled prevents direct transport methods from bypassing a lease,
// even during revocation when its grant contains no token.
func (l *Lease) GuestControlled() bool {
	l.RLock()
	defer l.RUnlock()
	return l.strict != nil
}

func (l *Lease) LegacyGuestGrant() Grant {
	l.RLock()
	defer l.RUnlock()
	s := l.strict
	if s == nil || !s.legacyGuest || s.check(s.lifetime) != nil {
		return Grant{}
	}
	return l.grantLocked()
}

// TransferLegacyGuest rotates the token even when the owner stays the same.
// The caller must check the Machine's legacy permission before requesting it.
func (l *Lease) TransferLegacyGuest(ctx context.Context, owner string) (Grant, error) {
	return l.TransferLegacyGuestChecked(ctx, owner, nil)
}

// TransferLegacyGuestChecked also validates the Machine after confirmed stop.
func (l *Lease) TransferLegacyGuestChecked(ctx context.Context, owner string, check func(context.Context) error) (Grant, error) {
	if owner != "agent" && owner != "manual" {
		return Grant{}, ErrControlDenied
	}
	return l.change(ctx, Handoff{Owner: owner, check: check}, legacyGuest)
}

func (l *Lease) ApplyLegacyGuest(ctx context.Context, token string, run func(context.Context, Dispatch) error) error {
	l.RLock()
	s := l.strict
	if err := s.check(ctx); err != nil {
		l.RUnlock()
		return err
	}
	if !s.legacyGuest || !s.matches(token) {
		l.RUnlock()
		return ErrControlDenied
	}
	t := ticket{lease: l, scope: s.scope, epoch: l.EpochLocked()}
	manual := l.OwnerLocked() == "manual"
	l.RUnlock()
	if !manual {
		return t.apply(ctx, run, nil)
	}

	return t.applyManual(ctx, token, run)
}

func (t ticket) applyManual(ctx context.Context, token string, run func(context.Context, Dispatch) error) error {
	// An interrupted manual request revokes every ticket for this token,
	// including a queued request with its own, still live context. Stop must
	// wait for the PTY receipt so run it independently of the gate holder.
	finished := make(chan struct{})
	var stopErr error
	disconnect := func() {
		defer close(finished)
		cleanup, cancel := context.WithTimeout(context.Background(), LegacyStopTimeout)
		defer cancel()
		stopErr = t.lease.DisconnectManual(cleanup, t.epoch, token)
	}
	stop := context.AfterFunc(ctx, disconnect)
	err := t.apply(ctx, run, func() {
		if ctx.Err() != nil {
			// DisconnectManual cancels this scope before trying to drain
			// the gate. Only wait for revocation here, never for Stop.
			select {
			case <-t.scope.Done():
			case <-finished:
			}
		}
	})
	if stop() {
		if ctx.Err() == nil {
			return err
		}
		disconnect()
	}
	<-finished
	if err == nil {
		err = ctx.Err()
	}
	if errors.Is(stopErr, ErrFrozen) {
		return errors.Join(err, stopErr)
	}
	return err
}
