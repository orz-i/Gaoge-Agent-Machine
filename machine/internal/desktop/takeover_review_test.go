package desktop_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/desktop"
)

func TestPhysicalTakeoverDuringFirstTargetCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, "shared")
		f.host()
		checking := make(chan struct{})
		f.inspect = func(ctx context.Context, target desktop.Target) (desktop.Binding, error) {
			if target.Action.Kind != "" {
				close(checking)
				<-ctx.Done()
			}
			return f.bind, ctx.Err()
		}
		s, created := f.open(t)
		a := observe(t, s, created)
		result := make(chan error, 1)
		go func() {
			_, err := s.Action(t.Context(), a)
			result <- err
		}()
		<-checking
		// The observation has been consumed, but no native input was sent.
		if s.Current(a.ObservationID) || f.batches.Load() != 0 {
			t.Fatal("expected the action to be checking its first target")
		}
		f.opts.Lease.RLock()
		_, _, consumed := f.opts.Lease.StateLocked()
		f.opts.Lease.RUnlock()
		if !consumed {
			t.Fatal("host lease still accepts the observation during preflight")
		}
		if err := s.PhysicalTakeover(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := <-result; !errors.Is(err, desktop.ErrNotDelivered) || errors.Is(err, desktop.ErrOutcomeUnknown) {
			t.Fatalf("action interrupted before first dispatch, got %v", err)
		}
		f.opts.Lease.RLock()
		owner, epoch, needed := f.opts.Lease.StateLocked()
		f.opts.Lease.RUnlock()
		if owner != "manual" || epoch != 2 || !needed || s.Info().ControlEpoch != epoch || f.batches.Load() != 0 || f.stops.Load() != 1 {
			t.Fatalf("host lease after takeover: owner=%s epoch=%d needed=%t batches=%d stops=%d", owner, epoch, needed, f.batches.Load(), f.stops.Load())
		}
		if _, err := s.Action(t.Context(), a); !errors.Is(err, control.ErrControlDenied) {
			t.Fatalf("previous lease remained valid: %v", err)
		}
	})
}
