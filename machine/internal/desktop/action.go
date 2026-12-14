package desktop

import (
	"context"
	"errors"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/lifecycle"
)

func (s *Session) recheck(ctx context.Context, target Target, view string) error {
	current, err := s.check(ctx, target)
	if err != nil || current == view {
		return err
	}
	err = control.ErrStaleObservation
	if target.WindowID != "" {
		err = v1.ErrElementStale
	}
	s.Invalidate(err)
	return err
}

type input struct {
	*Session
	action  v1.DesktopStrictAction
	target  Target
	view    string
	owner   string
	sent    bool
	receipt Receipt
}

// Action returns ErrNotDelivered only when no send was attempted. Once a
// batch starts, any failure (including cancellation) is ErrOutcomeUnknown.
// Both are terminal for this observation. Never replay an uncertain action.
func (s *Session) Action(ctx context.Context, a v1.DesktopStrictAction) (v1.DesktopActionResult, error) {
	if s.lease == nil {
		return v1.DesktopActionResult{}, errors.Join(ErrNotDelivered, control.ErrControlDenied)
	}
	if err := a.ValidateFor(*s.info.Bound, s.info.Width, s.info.Height); err != nil {
		return v1.DesktopActionResult{}, errors.Join(ErrNotDelivered, err)
	}
	if a.X != nil {
		a.X, a.Y = new(*a.X), new(*a.Y)
	}
	if a.Text != nil {
		a.Text = new(*a.Text)
	}
	proof := control.Proof{Token: a.ControlToken, ExpectedEpoch: a.ExpectedEpoch, ObservationID: a.ObservationID}
	in := input{Session: s, action: a, target: Target{WindowID: a.WindowID, Ref: a.Ref, Action: a.Spec()}}
	if a.X != nil {
		in.target.X, in.target.Y = *a.X, *a.Y
	}
	if err := s.lease.Apply(ctx, proof, in.binding, in.run); err != nil {
		return v1.DesktopActionResult{}, in.failure(err)
	}
	return in.result(), nil
}

func (in *input) failure(err error) error {
	if in.sent || errors.Is(err, control.ErrFrozen) || errors.Is(err, ErrOutcomeUnknown) {
		return errors.Join(ErrOutcomeUnknown, err)
	}
	if in.action.Mode == "accessibility" && errors.Is(err, control.ErrStaleObservation) {
		return errors.Join(ErrNotDelivered, v1.ErrElementStale, err)
	}
	return errors.Join(ErrNotDelivered, err)
}

// binding is called under the lease. Only consult cached, immutable state.
func (in *input) binding() (string, error) {
	o := in.observed
	if o == nil || o.id != in.action.ObservationID || o.epoch != in.action.ExpectedEpoch {
		return "", control.ErrStaleObservation
	}
	return o.key, in.live()
}

func (in *input) prepareInput(ctx context.Context) error {
	in.mu.RLock()
	o := in.observed
	in.owner = in.lease.OwnerLocked()
	in.mu.RUnlock()
	if o == nil || o.id != in.action.ObservationID {
		return control.ErrStaleObservation
	}
	if in.action.Mode == "accessibility" {
		e := o.elements[in.action.Ref]
		if err := in.action.ValidateElement(e.public); err != nil {
			return err
		}
		in.action.Ref, in.target.Ref = e.native, e.native
	} else if !o.frame {
		return control.ErrStaleObservation
	}
	in.view = o.view
	return in.recheck(ctx, in.target, in.view)
}

func (in *input) run(ctx context.Context, fence control.Dispatch) error {
	if err := in.prepareInput(ctx); err != nil {
		return err
	}
	var failed error
	dispatch := func(batch func() error) error {
		if failed == nil {
			failed = in.send(ctx, fence, batch)
		}
		return failed
	}
	a := in.action
	a.ControlToken = ""
	receipt, err := in.driver.Execute(ctx, a, dispatch)
	if failed != nil && !errors.Is(err, failed) {
		err = errors.Join(failed, err)
	}
	if err == nil && !in.sent {
		err = errors.New("desktop driver returned success without dispatch")
	}
	if err == nil {
		// The requested operation may legitimately change focus or the tree.
		_, err = in.check(ctx, Target{})
	}
	if err != nil {
		return in.interrupt(err)
	}
	in.receipt = receipt
	return nil
}

func (in *input) send(ctx context.Context, fence control.Dispatch, batch func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if batch == nil {
		return control.ErrStaleObservation
	}
	if err := in.recheck(ctx, in.target, in.view); err != nil {
		return err
	}
	return fence(func() error {
		in.stopped = false
		in.sent = true
		return batch()
	})
}

func (in *input) interrupt(err error) error {
	if errors.Is(err, ErrLocked) || errors.Is(err, ErrEvidenceLost) || errors.Is(err, lifecycle.ErrClosed) {
		in.Invalidate(err)
	}
	if !in.sent {
		return err
	}
	// Hold the operation gate until the driver has acknowledged the stop.
	// A failed confirmation is terminal even if a transfer is also waiting.
	ctx, cancel := context.WithTimeout(context.Background(), stopTimeout)
	defer cancel()
	stopWatch := context.AfterFunc(ctx, func() { in.cancel(errors.Join(control.ErrFrozen, ctx.Err())) })
	defer stopWatch()
	if stopErr := in.driver.Stop(ctx); stopErr != nil || ctx.Err() != nil {
		failure := errors.Join(err, control.ErrFrozen, stopErr, ctx.Err())
		in.cancel(failure)
		return failure
	}
	in.stopped = true
	return err
}

func (in *input) result() v1.DesktopActionResult {
	r := v1.DesktopActionResult{
		OK: true, Method: "input", Delivery: v1.DesktopDeliveryUnverified, Retry: new(false),
		ControlOwner: in.owner, ControlEpoch: in.action.ExpectedEpoch, ObservationNeeded: true,
		DisplayID: in.info.DisplayID, Width: in.info.Width, Height: in.info.Height,
	}
	if in.action.Mode == "accessibility" {
		r.Method = in.action.Mode
	}
	if in.receipt.EffectReadBack {
		r.Delivery = v1.DesktopDeliveryVerified
	}
	return r
}
