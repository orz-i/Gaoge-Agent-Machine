package desktop_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/desktop"
)

func TestDesktopExpiryInterruptsBatchAndQueuedObservation(t *testing.T) {
	for _, policy := range []string{"shared", "isolated"} {
		t.Run(policy, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t, policy)
				if policy == "shared" {
					f.host()
				}
				const lifetime = 1500 * time.Millisecond
				f.opts.Info.ExpiresAt = time.Now().Add(lifetime).UTC().Format(time.RFC3339Nano)
				f.execute = func(ctx context.Context, _ v1.DesktopStrictAction, dispatch desktop.Dispatch) (desktop.Receipt, error) {
					if err := dispatch(f.send); err != nil {
						return desktop.Receipt{}, err
					}
					<-ctx.Done()
					// A delayed worker must not send a second batch after expiry.
					return desktop.Receipt{}, dispatch(f.send)
				}
				s, created := f.open(t)
				a := observe(t, s, created)
				input, capture := make(chan error, 1), make(chan error, 1)
				go func() {
					_, err := s.Action(t.Context(), a)
					input <- err
				}()
				synctest.Wait()
				go func() {
					_, err := s.Screenshot(t.Context(), a.ControlToken, v1.DesktopScreenshotOptions{})
					capture <- err
				}()
				synctest.Wait()
				if len(input)+len(capture) != 0 || f.batches.Load() != 1 || f.frames.Load() != 1 {
					t.Fatal("expected one batch in flight with the second observation queued")
				}
				time.Sleep(lifetime) // Synthetic time, exactly the session deadline.
				synctest.Wait()
				if len(input) != 1 || len(capture) != 1 || !errors.Is(s.Cause(), context.DeadlineExceeded) {
					t.Fatal("expiry did not terminate both operations")
				}
				if err := <-input; !errors.Is(err, desktop.ErrOutcomeUnknown) || errors.Is(err, desktop.ErrNotDelivered) {
					t.Fatalf("expired after dispatch, got %v", err)
				}
				if <-capture == nil || s.Current(a.ObservationID) || f.batches.Load() != 1 || f.frames.Load() != 1 || f.stops.Load() != 1 || f.closes.Load() != 1 {
					t.Fatalf("batches=%d frames=%d stops=%d closes=%d", f.batches.Load(), f.frames.Load(), f.stops.Load(), f.closes.Load())
				}
			})
		})
	}
}
