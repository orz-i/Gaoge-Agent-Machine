package control

import (
	"context"
	"errors"

	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/lifecycle"
)

// Handoff is built by the driver. Authorized must come from the service's
// decision for this session and target owner, never from remote input.
type Handoff struct {
	Owner         string
	ExpectedEpoch uint64
	Token         string
	Authorized    bool
	check         func(context.Context) error // legacy Machine revalidation after Stop
}

// TransferStrict permits explicit manual claims (including reclaims without
// a lost token). Handback additionally requires the current manual token.
// Supply a bounded context for draining and releasing input.
func (l *Lease) TransferStrict(ctx context.Context, req Handoff) (Grant, error) {
	return l.change(ctx, req, remote)
}

// DisconnectManual releases only the disconnecting operator's inputs. Pass a
// fresh cleanup context, independent of the disconnected request.
func (l *Lease) DisconnectManual(ctx context.Context, epoch uint64, token string) error {
	_, err := l.change(ctx, Handoff{Owner: "manual", ExpectedEpoch: epoch, Token: token}, disconnect)
	return err
}

// PhysicalTakeover is for trusted local input only. It preempts even a remote
// handback in progress. Like disconnect it leaves manual control unclaimed.
func (l *Lease) PhysicalTakeover(ctx context.Context) error {
	_, err := l.change(ctx, Handoff{Owner: "manual"}, physical)
	return err
}

type changeKind uint8

const (
	remote changeKind = iota
	disconnect
	physical
	legacyGuest
)

type stop struct {
	done     chan struct{}
	physical bool
	err      error
}

func (l *Lease) allowedLocked(req Handoff, kind changeKind) bool {
	s := l.strict
	if kind != disconnect && (s.legacyGuest || kind == legacyGuest) {
		return s.legacyGuest && kind == legacyGuest && s.stopping == nil
	}
	if kind == physical {
		return s.AllowPhysical
	}
	if s.stopping != nil || req.ExpectedEpoch != l.EpochLocked() {
		return false
	}
	manual := l.OwnerLocked() == "manual" && s.matches(req.Token)
	if kind == disconnect {
		return manual
	}
	if !req.Authorized {
		return false
	}
	switch req.Owner {
	case "agent":
		return manual
	case "manual":
		return req.Token == "" || s.matches(req.Token)
	default:
		return false
	}
}

func (l *Lease) change(ctx context.Context, req Handoff, kind changeKind) (Grant, error) {
	l.Lock()
	s := l.strict
	if err := s.check(ctx); err != nil {
		l.Unlock()
		return Grant{}, err
	}
	if !l.allowedLocked(req, kind) {
		l.Unlock()
		return Grant{}, ErrControlDenied
	}
	if pending := s.stopping; pending != nil {
		// Only physical input can join an existing stop. There is no
		// intervening dispatch, so one driver confirmation covers both.
		pending.physical = true
		l.Unlock()
		select {
		case <-pending.done:
			return Grant{}, pending.err
		case <-ctx.Done():
			return Grant{}, l.stopTimeout(pending, ctx.Err())
		}
	}
	s.stopping = &stop{done: make(chan struct{})}
	s.token = ""
	l.RequireObservationLocked(true)
	l.Unlock()
	s.notify()

	// Revocation must precede waiting on the gate. The previous owner and
	// epoch remain visible, without authority, until the atomic commit.
	err := s.drain(ctx, req.check)
	l.Lock()
	grant, err := l.finishLocked(ctx, req.Owner, kind, err)
	l.Unlock()
	s.notify()
	return grant, err
}

func (l *Lease) stopTimeout(pending *stop, err error) error {
	l.Lock()
	defer l.Unlock()
	if l.strict.stopping == pending {
		return l.strict.freezeLocked(err)
	}
	return pending.err
}

func (s *strictState) freezeLocked(err error) error {
	if s.frozen == nil {
		s.frozen = errors.Join(ErrFrozen, err)
	}
	return s.frozen
}

func (s *strictState) drain(ctx context.Context, check func(context.Context) error) error {
	op, done, err := Operation(ctx, s.lifetime, s.Gate, InheritRequest)
	if err != nil {
		return err
	}
	// A late driver reply cannot grant control. Keep the gate until the
	// driver exits, even when cancellation reaches the caller first.
	result := make(chan error, 1)
	go func() {
		err := s.Stop(op)
		done()
		// The old credential is already gone and stopping still excludes
		// other grants. Remote revalidation must not tie up the PTY gate.
		if err == nil && check != nil && ctx.Err() == nil {
			err = check(ctx)
		}
		result <- err
	}()
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-s.lifetime.Done():
		return lifecycle.ErrClosed
	}
}

func (l *Lease) finishLocked(ctx context.Context, owner string, kind changeKind, err error) (Grant, error) {
	s := l.strict
	pending := s.stopping
	s.stopping = nil
	defer close(pending.done)
	if err == nil {
		err = s.check(ctx)
	}
	if err != nil {
		pending.err = s.freezeLocked(err)
		return Grant{}, pending.err
	}
	if pending.physical {
		owner = "manual"
	}
	l.advanceLocked(owner)
	if kind != remote && kind != legacyGuest {
		return Grant{}, nil
	}
	if pending.physical {
		return Grant{}, ErrControlDenied
	}
	return l.issueLocked(), nil
}
