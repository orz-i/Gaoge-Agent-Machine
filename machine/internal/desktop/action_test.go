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
)

func TestBoundArgumentsAndReadBack(t *testing.T) {
	f := newFixture(t, "shared")
	f.execute = func(_ context.Context, a v1.DesktopStrictAction, dispatch desktop.Dispatch) (desktop.Receipt, error) {
		if a.ControlToken != "" || *a.X != 0 || *a.Y != 0 {
			t.Fatal("driver received credentials or incorrect pixel arguments")
		}
		return desktop.Receipt{EffectReadBack: true}, dispatch(f.send)
	}
	s, created := f.open(t)
	created.Bound.Actions[0] = v1.DesktopActionSpec{Kind: "key", Key: "a"}
	created.Displays[0].Width++
	listed := s.Info()
	listed.Bound.Observations[0] = "tree"
	if listed.Displays[0].Width != f.bind.Display.Width || listed.Bound.Actions[0].Kind != "type" {
		t.Fatal("mutating a receipt changed the binding")
	}
	for _, opts := range []v1.DesktopScreenshotOptions{{DisplayID: "other"}, {Region: &v1.DesktopRect{}}, {MaxWidth: 320}} {
		if _, err := s.Screenshot(t.Context(), created.Control.Token, opts); err == nil {
			t.Fatal("accepted alternate or partial frame")
		}
	}
	if _, err := s.Screenshot(t.Context(), "", v1.DesktopScreenshotOptions{}); !errors.Is(err, control.ErrControlDenied) || f.frames.Load() != 0 {
		t.Fatalf("unauthorized capture: %v, frames=%d", err, f.frames.Load())
	}
	a := observe(t, s, created)
	a.Kind, a.CoordSpace, a.Button, a.Text = "click", "frame", "left", nil
	a.X, a.Y = new(0), new(0)
	for _, mutate := range []func(*v1.DesktopStrictAction){
		func(a *v1.DesktopStrictAction) { a.Y = nil },
		func(a *v1.DesktopStrictAction) { a.X = new(created.Width) },
		func(a *v1.DesktopStrictAction) { a.Button = "right" },
		func(a *v1.DesktopStrictAction) { a.ControlToken = "wrong" },
		func(a *v1.DesktopStrictAction) { a.ExpectedEpoch++ },
		func(a *v1.DesktopStrictAction) { a.ObservationID = "another" },
		func(a *v1.DesktopStrictAction) {
			a.Kind, a.Key, a.X, a.Y, a.CoordSpace, a.Button = "key", "a", nil, nil, "", ""
		},
	} {
		bad := a
		mutate(&bad)
		if _, err := s.Action(t.Context(), bad); !errors.Is(err, desktop.ErrNotDelivered) || f.batches.Load() != 0 {
			t.Fatalf("invalid action: %v", err)
		}
	}
	r, err := s.Action(t.Context(), a)
	if err != nil || r.Delivery != v1.DesktopDeliveryVerified || f.batches.Load() != 1 {
		t.Fatalf("verified pixel zero: %v, result=%+v", err, r)
	}
}

func TestDeliveryFollowsDispatchBoundary(t *testing.T) {
	failure := errors.New("driver error")
	for _, scenario := range []string{"preflight", "missing dispatch", "send", "reply", "interrupted", "lost target", "revoked", "worker death", "release failed"} {
		t.Run(scenario, func(t *testing.T) {
			f := newFixture(t, "isolated")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var revoked, replaced atomic.Bool
			f.opts.Reauthorize = func(ctx context.Context) error {
				if revoked.Load() {
					return failure
				}
				return ctx.Err()
			}
			f.inspect = func(ctx context.Context, _ desktop.Target) (desktop.Binding, error) {
				b := f.bind
				if replaced.Load() {
					b.View = "new-focus"
				}
				return b, ctx.Err()
			}
			if scenario == "release failed" {
				f.stop = func(context.Context) error { return failure }
			}
			f.execute = func(_ context.Context, _ v1.DesktopStrictAction, dispatch desktop.Dispatch) (desktop.Receipt, error) {
				switch scenario {
				case "preflight":
					return desktop.Receipt{}, failure
				case "missing dispatch":
					return desktop.Receipt{EffectReadBack: true}, nil
				case "send":
					if err := dispatch(func() error { f.batches.Add(1); return failure }); !errors.Is(err, failure) {
						t.Fatal(err)
					}
					if err := dispatch(f.send); !errors.Is(err, failure) {
						t.Fatal("driver could replay a failed send")
					}
					return desktop.Receipt{EffectReadBack: true}, nil // cannot hide dispatch failure
				}
				if err := dispatch(f.send); err != nil {
					return desktop.Receipt{}, err
				}
				switch scenario {
				case "reply", "release failed":
					return desktop.Receipt{}, failure
				case "interrupted":
					cancel()
				case "lost target":
					replaced.Store(true)
					return desktop.Receipt{}, dispatch(f.send)
				case "revoked":
					revoked.Store(true)
					return desktop.Receipt{}, dispatch(f.send)
				case "worker death":
					close(f.done)
				}
				return desktop.Receipt{EffectReadBack: true}, nil
			}
			s, created := f.open(t)
			a := observe(t, s, created)
			r, err := s.Action(ctx, a)
			want, count := desktop.ErrOutcomeUnknown, int32(1)
			if scenario == "preflight" || scenario == "missing dispatch" {
				want, count = desktop.ErrNotDelivered, 0
			}
			if !errors.Is(err, want) || errors.Is(err, desktop.ErrNotDelivered) == errors.Is(err, desktop.ErrOutcomeUnknown) || r.OK || r.Delivery != "" {
				t.Fatalf("unexpected receipt: %+v, err=%v", r, err)
			}
			if scenario == "interrupted" && !errors.Is(err, context.Canceled) || scenario == "release failed" && !errors.Is(err, control.ErrFrozen) {
				t.Fatalf("lost cause: %v", err)
			}
			if _, err := s.Action(t.Context(), a); err == nil || f.batches.Load() != count || s.Current(a.ObservationID) {
				t.Fatalf("replay: %v dispatches=%d", err, f.batches.Load())
			}
			if scenario == "release failed" || scenario == "revoked" || scenario == "worker death" {
				<-s.Done()
			}
		})
	}
}

func TestUnverifiedRequiresANewObservation(t *testing.T) {
	f := newFixture(t, "shared")
	s, created := f.open(t)
	a := observe(t, s, created)
	snapshot, err := s.Snapshot(t.Context(), created.Control.Token, v1.DesktopElementQuery{})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{a.ObservationID, snapshot.ObservationID} {
		a.ObservationID = id
		if _, err := s.Action(t.Context(), a); !errors.Is(err, control.ErrStaleObservation) || f.batches.Load() != 0 {
			t.Fatalf("superseded frame or listing authorized input: %v", err)
		}
	}
	a = observe(t, s, created)
	r, err := s.Action(t.Context(), a)
	if err != nil || r.Delivery != v1.DesktopDeliveryUnverified || r.Retry == nil || *r.Retry || !r.ObservationNeeded {
		t.Fatalf("acknowledgement without read-back: %+v %v", r, err)
	}
}

func TestPolicyRevokedDuringBatchProofOrWorkerWait(t *testing.T) {
	for _, scenario := range []string{"proof", "worker wait"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t, "shared")
				f.host()
				var revoked atomic.Bool
				denied := errors.New("policy withdrawn")
				f.opts.Reauthorize = func(ctx context.Context) error {
					if revoked.Load() {
						return denied
					}
					return ctx.Err()
				}
				var checks int
				f.inspect = func(ctx context.Context, target desktop.Target) (desktop.Binding, error) {
					// Real host drivers consult their cache under the shared lease.
					f.opts.Lease.Lock()
					defer f.opts.Lease.Unlock()
					if target.Action.Kind == "type" {
						checks++
						if scenario == "proof" && checks == 2 {
							revoked.Store(true)
						}
					}
					return f.bind, ctx.Err()
				}
				f.execute = func(ctx context.Context, _ v1.DesktopStrictAction, dispatch desktop.Dispatch) (desktop.Receipt, error) {
					if err := dispatch(f.send); err != nil {
						return desktop.Receipt{}, err
					}
					revoked.Store(true)
					<-ctx.Done()
					return desktop.Receipt{}, ctx.Err()
				}
				s, created := f.open(t)
				a := observe(t, s, created)
				start := time.Now()
				_, err := s.Action(t.Context(), a)
				if scenario == "proof" {
					if !errors.Is(err, denied) || !errors.Is(err, desktop.ErrNotDelivered) || f.batches.Load() != 0 {
						t.Fatalf("dispatch after policy loss: %v", err)
					}
				} else if !errors.Is(err, desktop.ErrOutcomeUnknown) || f.batches.Load() != 1 || time.Since(start) > time.Second {
					t.Fatalf("pending send survived revocation: %v", err)
				}
			})
		})
	}
}
