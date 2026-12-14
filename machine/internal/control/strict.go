package control

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"

	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/lifecycle"
)

var (
	ErrControlDenied    = errors.New("desktop control credentials rejected")
	ErrStaleObservation = errors.New("a fresh desktop observation is required")
	ErrFrozen           = errors.New("desktop input frozen: stop or release unconfirmed")
)

// StrictOptions attaches a writable desktop's existing one-slot action gate
// and EventHub.NotifyState to its lease. Stop must confirm that any previously
// sent input has stopped and release tracked inputs, honoring the context.
// It runs with the gate held and the lease unlocked. Only a shared desktop
// with a trusted local input source may opt in to physical takeover.
type StrictOptions struct {
	Gate          chan struct{}
	Stop          func(context.Context) error
	Notify        func()
	AllowPhysical bool
}

// Options and lifetime are immutable. Lease guards all other fields. The
// scope covers waiters and the gate holder and is revoked by activeCancel.
type strictState struct {
	StrictOptions
	lifetime, scope        context.Context
	legacyGuest            bool
	token                  string
	observationID, binding string
	stopping               *stop
	frozen                 error
}

// Negotiated desktops return Grant only at creation and successful remote
// transfer. Only the legacy Guest wire protocol exposes its token on listing.
type Grant struct {
	Owner string
	Epoch uint64
	Token string
}

// InitStrict must be called once on a fresh lease before publishing the
// desktop. A read-only desktop has no lease.
func (l *Lease) InitStrict(lifetime context.Context, opts StrictOptions) (Grant, error) {
	return l.initDesktop(lifetime, opts, "")
}

func (l *Lease) initDesktop(lifetime context.Context, opts StrictOptions, legacyToken string) (Grant, error) {
	l.Lock()
	defer l.Unlock()
	if lifetime == nil || lifetime.Err() != nil {
		return Grant{}, lifecycle.ErrClosed
	}
	if l.strict != nil || l.controlEpoch != 0 || l.activeCancel != nil || cap(opts.Gate) != 1 || len(opts.Gate) != 1 || opts.Stop == nil {
		return Grant{}, ErrControlDenied
	}
	l.strict = &strictState{StrictOptions: opts, lifetime: lifetime, legacyGuest: legacyToken != ""}
	l.RequireObservationLocked(true)
	if legacyToken != "" {
		l.strict.token = legacyToken
		return l.grantLocked(), nil
	}
	return l.issueLocked(), nil
}

func (l *Lease) issueLocked() Grant {
	if l.strict.legacyGuest {
		var data [16]byte
		rand.Read(data[:])
		l.strict.token = hex.EncodeToString(data[:])
	} else {
		l.strict.token = rand.Text()
	}
	return l.grantLocked()
}

func (l *Lease) grantLocked() Grant {
	return Grant{Owner: l.OwnerLocked(), Epoch: l.EpochLocked(), Token: l.strict.token}
}

// FrozenLocked returns the retained stop failure, if any. A frozen lease
// cannot be reclaimed. The driver must close a failed private session.
func (l *Lease) FrozenLocked() error {
	if l.strict == nil {
		return nil
	}
	return l.strict.frozen
}

func (s *strictState) matches(token string) bool {
	return token != "" && subtle.ConstantTimeCompare([]byte(s.token), []byte(token)) == 1
}

func (s *strictState) notify() {
	if s.Notify != nil {
		s.Notify()
	}
}

func (s *strictState) check(ctx context.Context) error {
	switch {
	case s == nil || ctx == nil:
		return ErrControlDenied
	case s.frozen != nil:
		return s.frozen
	case s.lifetime.Err() != nil:
		return lifecycle.ErrClosed
	default:
		return ctx.Err()
	}
}
