package desktop_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/desktop"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/lifecycle"
)

func manual(epoch uint64) v1.DesktopStrictControl {
	return v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: epoch}
}

func TestPhysicalTakeoverManualDisconnectAndReclaim(t *testing.T) {
	f := newFixture(t, "shared")
	f.host()
	s, created := f.open(t)
	ctx := t.Context()
	a := observe(t, s, created)
	if err := f.opts.Lease.Transfer(ctx, "desktop", "manual", nil, nil); !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("host lease still permits legacy transfer: %v", err)
	}
	if err := s.PhysicalTakeover(ctx); err != nil {
		t.Fatal(err)
	}
	if s.Current(a.ObservationID) || f.opts.Lease.Owner() != "manual" || s.Info().ControlEpoch != 2 {
		t.Fatal("physical takeover did not revoke the actual host lease")
	}
	s.Invalidate(desktop.ErrLocked)
	if _, err := s.Control(ctx, manual(2), true); !errors.Is(err, desktop.ErrLocked) {
		t.Fatalf("issued grant while locked: %v", err)
	}
	if err := s.Check(ctx); err != nil || s.Info().DesktopLocked || !s.Info().ObservationNeeded {
		t.Fatalf("unlock must permit reclaim and require a new observation: %v", err)
	}
	if _, err := s.Screenshot(ctx, a.ControlToken, v1.DesktopScreenshotOptions{}); !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("agent still observing: %v", err)
	}
	for _, req := range []v1.DesktopStrictControl{manual(1), {Owner: "agent", ExpectedEpoch: 2, ControlToken: a.ControlToken}} {
		if _, err := s.Control(ctx, req, true); !errors.Is(err, control.ErrControlDenied) {
			t.Fatalf("rejected control: %v", err)
		}
	}
	m, err := s.Control(ctx, manual(2), true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.DisconnectManual(ctx, 3, "wrong"); !errors.Is(err, control.ErrControlDenied) {
		t.Fatal(err)
	}
	if err := s.DisconnectManual(ctx, 3, m.Token); err != nil {
		t.Fatal(err)
	}
	if state := s.Info(); state.ControlOwner != "manual" || state.ControlEpoch != 4 || !state.ObservationNeeded || state.Control.Token != "" {
		t.Fatal("manual disconnect failed to clear authority")
	}
	if _, err := s.Control(ctx, v1.DesktopStrictControl{Owner: "agent", ExpectedEpoch: 4, ControlToken: m.Token}, true); !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("accepted disconnected token: %v", err)
	}
	m2, err := s.Control(ctx, manual(4), true)
	if err != nil || m.Token == m2.Token || m2.ControlEpoch != 5 {
		t.Fatalf("manual reclaim failed: %v", err)
	}
	private := newFixture(t, "isolated")
	isolated, _ := private.open(t)
	if err := isolated.PhysicalTakeover(ctx); !errors.Is(err, control.ErrControlDenied) || private.stops.Load() != 0 {
		t.Fatalf("physical override crossed into private desktop: %v", err)
	}
}

type transferResult struct {
	grant v1.DesktopControlResult
	err   error
}

func transfer(ctx context.Context, s *desktop.Session) <-chan transferResult {
	transferred := make(chan transferResult, 1)
	go func() {
		grant, err := s.Control(ctx, manual(1), true)
		transferred <- transferResult{grant, err}
	}()
	return transferred
}

func TestTransferRevokesQueuedWorkWithoutWaitingForHostGate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, "shared")
		f.host()
		s, created := f.open(t)
		a := observe(t, s, created)
		<-f.opts.Gate
		queued := make(chan error, 2)
		go func() {
			_, err := s.Action(t.Context(), a)
			queued <- err
		}()
		synctest.Wait()
		go func() {
			_, err := s.Screenshot(t.Context(), a.ControlToken, v1.DesktopScreenshotOptions{})
			queued <- err
		}()
		synctest.Wait()
		blocked := len(queued) == 0 && s.Info().ObservationNeeded
		claim := transfer(t.Context(), s)
		synctest.Wait()
		canceled := len(queued) == 2 && len(claim) == 0
		f.opts.Gate <- struct{}{}
		if !blocked || !canceled || <-queued == nil || <-queued == nil || f.batches.Load() != 0 || f.frames.Load() != 1 {
			t.Fatalf("queued work bypassed revocation: blocked=%v canceled=%v", blocked, canceled)
		}
		if result := <-claim; result.err != nil || result.grant.Token == "" {
			t.Fatalf("grant failed: %v", result.err)
		}
	})
}

func TestLongInputInterruptedBeforeNextBatchAndStopConfirmed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, "isolated")
		reply := make(chan struct{})
		released := make(chan struct{})
		var interrupted atomic.Bool
		f.execute = func(ctx context.Context, _ v1.DesktopStrictAction, dispatch desktop.Dispatch) (desktop.Receipt, error) {
			if err := dispatch(f.send); err != nil {
				return desktop.Receipt{}, err
			}
			<-ctx.Done()
			interrupted.Store(true)
			<-reply // completion of a previously submitted batch
			return desktop.Receipt{}, dispatch(f.send)
		}
		f.stop = func(ctx context.Context) error {
			<-released
			return ctx.Err()
		}
		s, created := f.open(t)
		a := observe(t, s, created)
		input := make(chan error, 1)
		go func() {
			_, err := s.Action(t.Context(), a)
			input <- err
		}()
		synctest.Wait()
		claim := transfer(t.Context(), s)
		synctest.Wait()
		draining := interrupted.Load() && f.stops.Load() == 0 && len(claim) == 0
		close(reply)
		synctest.Wait()
		stopping := f.stops.Load() == 1 && len(claim) == 0
		close(released)
		if err := <-input; !errors.Is(err, desktop.ErrOutcomeUnknown) || !draining || !stopping || f.batches.Load() != 1 {
			t.Fatalf("input=%v draining=%v stopping=%v sends=%d", err, draining, stopping, f.batches.Load())
		}
		if result := <-claim; result.err != nil || result.grant.Token == "" || result.grant.ControlEpoch != 2 || f.stops.Load() != 1 {
			t.Fatalf("grant after drain: %v", result.err)
		}
	})
}

func TestNoFrameSurvivesPhysicalTakeoverOrLock(t *testing.T) {
	for _, event := range []string{"physical", "lock", "close"} {
		t.Run(event, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t, "shared")
				f.host()
				finish := make(chan struct{})
				f.capture = func(ctx context.Context) (v1.DesktopScreenshotResult, error) {
					<-finish
					if ctx.Err() == nil {
						t.Error("capture did not see synchronous revocation")
					}
					return f.shot, nil
				}
				s, state := f.open(t)
				capture := make(chan error, 1)
				go func() {
					shot, err := s.Screenshot(t.Context(), state.Control.Token, v1.DesktopScreenshotOptions{})
					if shot.ObservationID != "" || len(shot.PNG) > 0 {
						t.Error("escaped in-flight frame")
					}
					capture <- err
				}()
				synctest.Wait()
				complete := make(chan error, 1)
				switch event {
				case "physical":
					go func() { complete <- s.PhysicalTakeover(t.Context()) }()
				case "lock":
					f.opts.Lease.Lock()
					s.InvalidateLocked(desktop.ErrLocked)
					f.opts.Lease.Unlock()
					complete <- nil
				case "close":
					go func() { complete <- s.Close() }()
				}
				synctest.Wait()
				close(finish)
				if err := <-capture; err == nil {
					t.Fatal("published late frame")
				}
				if err := <-complete; err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

func TestUnconfirmedStopFreezesAndReclaimsDriver(t *testing.T) {
	for _, scenario := range []string{"release", "timeout"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t, "isolated")
				failure := errors.New("release blocked")
				f.stop = func(ctx context.Context) error {
					if scenario == "release" {
						return failure
					}
					<-ctx.Done()
					return ctx.Err()
				}
				s, created := f.open(t)
				a := observe(t, s, created)
				ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
				defer cancel()
				grant, err := s.Control(ctx, manual(1), true)
				if grant.Token != "" || !errors.Is(err, control.ErrFrozen) || !errors.Is(err, desktop.ErrOutcomeUnknown) {
					t.Fatalf("unconfirmed stop: %v", err)
				}
				if scenario == "release" && !errors.Is(err, failure) {
					t.Fatal("release error lost")
				}
				synctest.Wait()
				if _, err := s.Action(t.Context(), a); err == nil || f.closes.Load() != 1 || s.Current(a.ObservationID) {
					t.Fatalf("frozen input became active: %v", err)
				}
			})
		})
	}
}

func TestCloseReturnsGateBeforeHostCleanupAndRetainsFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, "shared")
		f.host()
		failure := errors.New("native cleanup failed")
		f.close = func() error {
			select {
			case <-f.opts.Gate:
				return failure
			default:
				return errors.New("close held the host gate")
			}
		}
		s, _, err := desktop.New(t.Context(), f.opts, f)
		if err != nil {
			t.Fatal(err)
		}
		closed := make(chan error, 2)
		for range 2 {
			go func() { closed <- s.Close() }()
		}
		for range 2 {
			if err := <-closed; !errors.Is(err, failure) {
				t.Fatal(err)
			}
		}
		if err := s.Check(t.Context()); !errors.Is(err, lifecycle.ErrClosed) || f.closes.Load() != 1 {
			t.Fatalf("closed driver: %v, closes=%d", err, f.closes.Load())
		}
	})
}

func TestFailedStopCanRequireTransportClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, "isolated")
		lost := errors.New("missing worker acknowledgement")
		teardown := errors.New("graceful close unconfirmed")
		unblock := make(chan struct{})
		f.execute = func(_ context.Context, _ v1.DesktopStrictAction, dispatch desktop.Dispatch) (desktop.Receipt, error) {
			return desktop.Receipt{}, errors.Join(dispatch(f.send), lost)
		}
		f.stop = func(context.Context) error {
			<-unblock // driver cannot finish until the transport is closed
			return lost
		}
		f.close = func() error {
			close(unblock)
			return teardown
		}
		s, state, err := desktop.New(t.Context(), f.opts, f)
		if err != nil {
			t.Fatal(err)
		}
		a := observe(t, s, state)
		start := time.Now()
		_, err = s.Action(t.Context(), a)
		if !errors.Is(err, lost) || !errors.Is(err, control.ErrFrozen) || !errors.Is(err, desktop.ErrOutcomeUnknown) || time.Since(start) > 10*time.Second {
			t.Fatalf("unacknowledged worker input: %v after %v", err, time.Since(start))
		}
		if err := s.Close(); !errors.Is(err, teardown) || !errors.Is(err, context.DeadlineExceeded) || f.closes.Load() != 1 {
			t.Fatalf("lost cleanup cause: %v", err)
		}
	})
}

func TestHostClosedBeforeSessionReleasesGate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, "shared")
		f.host()
		s, _ := f.open(t)
		<-f.opts.Gate // A parent cancellation already ran HostDesktop.Close.
		close(f.done)
		synctest.Wait()
		if err := s.Close(); err != nil || f.closes.Load() != 1 {
			t.Fatal("waited for a gate permanently consumed by the host")
		}
	})
}
