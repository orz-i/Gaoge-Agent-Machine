// Package desktoptest exercises adapters through the negotiated session API.
// Use only disposable fixtures. Run performs real writes on writable drivers.
package desktoptest

import (
	"context"
	"errors"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/desktop"
)

// Sample supplies a repeatable fixture action. For targeted input WindowID
// must identify a fixture window. Run selects the first eligible element and
// supplies the session-scoped reference, lease and proof.
type Sample struct {
	WindowID string
	Action   v1.DesktopStrictAction
}

// Run takes ownership of a fresh session and checks its advertised contract,
// including both control owners, observation consumption and shutdown.
func Run(t *testing.T, s *desktop.Session, created v1.DesktopSession, sample Sample) {
	t.Helper()
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	listed := s.Info()
	if listed.Control.Token != "" || listed.ID != created.ID || listed.Bound == nil {
		t.Fatal("listing exposed credentials or lost the binding")
	}
	if _, err := v1.EncodeDesktopJSON(created); err != nil {
		t.Fatal(err)
	}
	if err := s.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	if listed.Bound.InputPolicy == v1.DesktopPolicyReadOnly {
		observe(t, s, created, sample)
		if _, err := s.Action(t.Context(), sample.Action); !errors.Is(err, desktop.ErrNotDelivered) {
			t.Fatalf("read-only action lacked a negative receipt: %v", err)
		}
		if _, err := s.Control(t.Context(), manual(1), true); !errors.Is(err, control.ErrControlDenied) {
			t.Fatalf("read-only control: %v", err)
		}
	} else {
		write(t, s, created, sample)
		if _, err := s.Control(t.Context(), manual(1), false); !errors.Is(err, control.ErrControlDenied) {
			t.Fatalf("unsigned transfer: %v", err)
		}
		owner := transfer(t, s, created, manual(1))
		write(t, s, owner, sample)
		owner = transfer(t, s, owner, manual(2))
		transfer(t, s, owner, v1.DesktopStrictControl{Owner: "agent", ExpectedEpoch: 3, ControlToken: owner.Control.Token})
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.Done():
	default:
		t.Fatal("session remained live after close")
	}
	if err := s.Check(t.Context()); err == nil {
		t.Fatal("closed driver remained usable")
	}
}

func manual(epoch uint64) v1.DesktopStrictControl {
	return v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: epoch}
}

func transfer(t *testing.T, s *desktop.Session, old v1.DesktopSession, req v1.DesktopStrictControl) v1.DesktopSession {
	t.Helper()
	grant, err := s.Control(t.Context(), req, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := req.ValidateResult(grant, old.ID, old.Control.Token); err != nil {
		t.Fatal(err)
	}
	next := s.Info()
	if next.Control.Token != "" || next.ControlEpoch != grant.ControlEpoch || !next.ObservationNeeded {
		t.Fatal("invalid listing after control transfer")
	}
	next.Control.Token = grant.Token
	return next
}

func write(t *testing.T, s *desktop.Session, state v1.DesktopSession, sample Sample) {
	t.Helper()
	a := observe(t, s, state, sample)
	a.ControlToken, a.ExpectedEpoch = state.Control.Token, state.ControlEpoch
	if !s.Current(a.ObservationID) || s.Info().ObservationNeeded {
		t.Fatal("capture did not satisfy the observation barrier")
	}
	bad := a
	bad.ControlToken = "invalid"
	if _, err := s.Action(t.Context(), bad); !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("foreign token: %v", err)
	}
	result, err := s.Action(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.ValidateResult(result, state); err != nil {
		t.Fatal(err)
	}
	checkConsumed(t, s, a)
}

func checkConsumed(t *testing.T, s *desktop.Session, a v1.DesktopStrictAction) {
	t.Helper()
	if s.Current(a.ObservationID) || !s.Info().ObservationNeeded {
		t.Fatal("consumed observation remained current")
	}
	if _, err := s.Action(t.Context(), a); !errors.Is(err, control.ErrStaleObservation) || !errors.Is(err, desktop.ErrNotDelivered) {
		t.Fatalf("replayed observation: %v", err)
	}
}

// RunInterrupted takes a fresh disposable writable driver. It cancels the
// caller after the first successful send and requires a confirmed stop.
// The fixture must permit that batch and remain live after cancellation.
func RunInterrupted(t *testing.T, opts desktop.Options, driver desktop.Driver, sample Sample) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	wrapped := &interruptDriver{Driver: driver, interrupt: cancel}
	s, state, err := desktop.New(t.Context(), opts, wrapped)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	a := observe(t, s, state, sample)
	a.ControlToken, a.ExpectedEpoch = state.Control.Token, state.ControlEpoch
	r, err := s.Action(ctx, a)
	if !errors.Is(err, desktop.ErrOutcomeUnknown) || errors.Is(err, desktop.ErrNotDelivered) || r.OK {
		t.Fatalf("interrupted dispatch lacks an unknown outcome: %v", err)
	}
	if wrapped.sends != 1 || !wrapped.stopped {
		t.Fatalf("sent %d batches, confirmed stop=%t", wrapped.sends, wrapped.stopped)
	}
	checkConsumed(t, s, a)
}

type interruptDriver struct {
	desktop.Driver
	interrupt context.CancelFunc
	sends     int
	stopped   bool
}

func (d *interruptDriver) Execute(ctx context.Context, a v1.DesktopStrictAction, dispatch desktop.Dispatch) (desktop.Receipt, error) {
	return d.Driver.Execute(ctx, a, func(send func() error) error {
		if err := dispatch(send); err != nil {
			return err
		}
		d.sends++
		d.interrupt()
		return nil
	})
}

func (d *interruptDriver) Stop(ctx context.Context) error {
	err := d.Driver.Stop(ctx)
	d.stopped = err == nil
	return err
}

func observe(t *testing.T, s *desktop.Session, state v1.DesktopSession, sample Sample) v1.DesktopStrictAction {
	t.Helper()
	ctx, token := t.Context(), state.Control.Token
	a := sample.Action
	if state.Bound.Observes(v1.DesktopObservationScreenshot) {
		frame, err := s.Screenshot(ctx, token, v1.DesktopScreenshotOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if err := frame.ValidateFor(state); err != nil {
			t.Fatal(err)
		}
		if err := s.CheckObservation(ctx, frame.ObservationID); err != nil {
			t.Fatal(err)
		}
		a.ObservationID = frame.ObservationID
		if state.Bound.InputPolicy != v1.DesktopPolicyReadOnly && a.Mode != "accessibility" {
			return a
		}
	}
	if !state.Bound.Observes(v1.DesktopObservationWindows) {
		return a
	}
	read := func(q v1.DesktopElementQuery) v1.DesktopSnapshot {
		t.Helper()
		got, err := s.Snapshot(ctx, token, q)
		if err != nil {
			t.Fatal(err)
		}
		if err := got.ValidateFor(state, q); err != nil {
			t.Fatal(err)
		}
		if err := s.CheckObservation(ctx, got.ObservationID); err != nil {
			t.Fatal(err)
		}
		return got
	}
	read(v1.DesktopElementQuery{})
	if state.Bound.Observes(v1.DesktopObservationTree) {
		tree := read(v1.DesktopElementQuery{IncludeTree: true, WindowID: sample.WindowID})
		a.ObservationID, a.WindowID = tree.ObservationID, sample.WindowID
		if a.Mode == "accessibility" {
			a.ControlToken, a.ExpectedEpoch = token, state.ControlEpoch
			for _, e := range tree.Elements {
				a.Ref = e.Ref
				if a.ValidateElement(e) == nil {
					return a
				}
			}
			t.Fatal("fixture has no eligible target")
		}
	}
	return a
}
