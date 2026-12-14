package desktop

import (
	"context"
	"errors"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
)

// Control requires the service's verified operator authorization for this
// machine, session, owner and epoch. Never populate authorized from the wire.
// Revocation and cancellation precede draining the gate and issuing a grant.
func (s *Session) Control(ctx context.Context, req v1.DesktopStrictControl, authorized bool) (v1.DesktopControlResult, error) {
	if !authorized || s.lease == nil {
		return v1.DesktopControlResult{}, control.ErrControlDenied
	}
	if err := req.ValidateFor(*s.info.Bound); err != nil {
		return v1.DesktopControlResult{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, stopTimeout)
	defer cancel()
	if err := s.authorize(ctx); err != nil {
		return v1.DesktopControlResult{}, err
	}
	if s.Info().DesktopLocked {
		return v1.DesktopControlResult{}, ErrLocked
	}
	grant, err := s.lease.TransferStrict(ctx, control.Handoff{
		Owner: req.Owner, ExpectedEpoch: req.ExpectedEpoch, Token: req.ControlToken, Authorized: authorized,
	})
	if err != nil {
		return v1.DesktopControlResult{}, s.transferError(err)
	}
	state := s.Info()
	if state.ControlEpoch != grant.Epoch || state.DesktopLocked || s.live() != nil || ctx.Err() != nil {
		return v1.DesktopControlResult{}, errors.Join(ErrOutcomeUnknown, ctx.Err(), s.live())
	}
	return v1.DesktopControlResult{
		ID: state.ID, Mode: grant.Owner, Token: grant.Token,
		ControlOwner: grant.Owner, ControlEpoch: grant.Epoch, ObservationNeeded: true,
	}, nil
}

// PhysicalTakeover is exclusively for a shared host's trusted local input or
// emergency callback. The revoked session remains manual without a remote token.
func (s *Session) PhysicalTakeover(ctx context.Context) error {
	if s.lease == nil {
		return control.ErrControlDenied
	}
	ctx, cancel := context.WithTimeout(ctx, stopTimeout)
	defer cancel()
	return s.transferError(s.lease.PhysicalTakeover(ctx))
}

// DisconnectManual releases only this manual owner's inputs. Use a fresh
// cleanup context, independent of the interrupted operation.
func (s *Session) DisconnectManual(ctx context.Context, epoch uint64, token string) error {
	if s.lease == nil {
		return control.ErrControlDenied
	}
	ctx, cancel := context.WithTimeout(ctx, stopTimeout)
	defer cancel()
	return s.transferError(s.lease.DisconnectManual(ctx, epoch, token))
}

// The lease calls stop after revocation, under the gate with its lock dropped.
func (s *Session) stop(ctx context.Context) error {
	s.mu.Lock()
	s.observed = nil
	s.mu.Unlock()
	// The interrupted action may already have confirmed the last send. A
	// subsequent send clears this flag on the same gate before dispatch.
	if !s.stopped {
		if err := s.driver.Stop(ctx); err != nil {
			return err
		}
	}
	s.stopped = false
	_, err := s.check(ctx, Target{})
	return err
}

func (s *Session) transferError(err error) error {
	if errors.Is(err, control.ErrFrozen) {
		s.cancel(err)
		return errors.Join(ErrOutcomeUnknown, err)
	}
	return err
}
