package control_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
)

type transferResult struct {
	grant control.Grant
	err   error
}

func (d *desktop) startTransfer(ctx context.Context, req control.Handoff) <-chan transferResult {
	result := make(chan transferResult, 1)
	go func() {
		grant, err := d.TransferStrict(ctx, req)
		result <- transferResult{grant, err}
	}()
	return result
}

func (d *desktop) denied(t *testing.T, req control.Handoff) {
	t.Helper()
	if grant, err := d.TransferStrict(t.Context(), req); !errors.Is(err, control.ErrControlDenied) || grant != (control.Grant{}) {
		t.Fatalf("unexpected grant or error for %q at %d: %v", req.Owner, req.ExpectedEpoch, err)
	}
}

func TestStrictAuthorizationManualReclaimAndDisconnect(t *testing.T) {
	var releases atomic.Int32
	d := newDesktop(t, false, func(context.Context) error { releases.Add(1); return nil })
	ctx := t.Context()
	p := d.observe(t, d.agent)
	for _, req := range []control.Handoff{
		{Owner: "manual", ExpectedEpoch: 1, Token: d.agent.Token},
		{Owner: "admin", ExpectedEpoch: 1, Authorized: true},
		handback(d.agent), manual(0), manual(2),
	} {
		d.denied(t, req)
	}
	if err := d.PhysicalTakeover(ctx); !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("physical input on a private desktop: %v", err)
	}
	if err := d.DisconnectManual(ctx, 1, d.agent.Token); !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("disconnected agent: %v", err)
	}
	d.state(t, "agent", 1, false)
	first := d.transfer(t, manual(1))
	if err := d.Apply(ctx, p, d.binding, failRun(t)); !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("previous proof: %v", err)
	}
	manualProof := d.observe(t, first)
	bad := handback(first)
	bad.Authorized = false
	d.denied(t, bad)
	bad.Authorized = true
	for _, token := range []string{"", d.agent.Token, "wrong"} {
		bad.Token = token
		d.denied(t, bad)
	}
	d.denied(t, manual(1))
	d.state(t, "manual", 2, false)
	second := d.transfer(t, manual(2))
	if second.Token == first.Token || releases.Load() != 2 {
		t.Fatalf("manual reclaim failed to rotate, releases=%d", releases.Load())
	}
	if err := d.DisconnectManual(ctx, first.Epoch, first.Token); !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("stale disconnect: %v", err)
	}
	manualProof.Token, manualProof.ExpectedEpoch = second.Token, second.Epoch
	if err := d.Apply(ctx, manualProof, d.binding, failRun(t)); !errors.Is(err, control.ErrStaleObservation) {
		t.Fatalf("rebound previous owner's observation: %v", err)
	}
	if err := d.DisconnectManual(ctx, second.Epoch, second.Token); err != nil {
		t.Fatal(err)
	}
	d.state(t, "manual", 4, true)
	d.denied(t, control.Handoff{Owner: "agent", ExpectedEpoch: 4, Token: second.Token, Authorized: true})
	if id, err := d.Observe(ctx, second.Token, d.binding, nil); id != "" || !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("disconnected credential acknowledged: %v", err)
	}
	third := d.transfer(t, manual(4))
	d.transfer(t, handback(third))
	if releases.Load() != 5 {
		t.Fatalf("release count=%d", releases.Load())
	}
}

func TestStrictTakeoverRevokesBeforeDrainAndRequiresStopConfirmation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		exit, confirm := make(chan struct{}), make(chan struct{})
		var batches, releases atomic.Int32
		d := newDesktop(t, false, func(context.Context) error {
			releases.Add(1)
			<-confirm
			return nil
		})
		proof := d.observe(t, d.agent)
		action := make(chan error, 1)
		cancelled := make(chan struct{})
		go func() {
			action <- d.Apply(ctx, proof, d.binding, func(op context.Context, dispatch control.Dispatch) error {
				input := func() error { batches.Add(1); return nil }
				if err := dispatch(input); err != nil {
					return err
				}
				<-op.Done()
				close(cancelled)
				<-exit
				return dispatch(input)
			})
		}()
		synctest.Wait()
		handoff := d.startTransfer(ctx, manual(1))
		synctest.Wait()
		select {
		case <-cancelled:
		default:
			t.Fatal("takeover waited for the full input before cancellation")
		}
		if len(handoff) != 0 || releases.Load() != 0 {
			t.Fatal("release or token issuance preceded local dispatch shutdown")
		}
		d.denied(t, manual(1))
		if _, err := d.Observe(ctx, proof.Token, d.binding, nil); !errors.Is(err, control.ErrControlDenied) {
			t.Fatalf("old token retained during drain: %v", err)
		}
		close(exit)
		synctest.Wait()
		if err := <-action; err == nil || batches.Load() != 1 || releases.Load() != 1 || len(handoff) != 0 {
			t.Fatalf("input=%v batches=%d stop=%d issued=%d", err, batches.Load(), releases.Load(), len(handoff))
		}
		d.denied(t, manual(1))
		close(confirm)
		result := <-handoff
		if result.err != nil || result.grant.Token == "" || result.grant.Epoch != 2 {
			t.Fatalf("grant after stop: %v", result.err)
		}
		d.state(t, "manual", 2, true)
		d.denied(t, manual(1))
	})
}

func TestStrictQueuedRequestsExpireBeforeGateIsReturned(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		d := newDesktop(t, false, nil)
		proof := d.observe(t, d.agent)
		<-d.gate
		queued := make(chan error, 2)
		go func() { queued <- d.Apply(ctx, proof, d.binding, failRun(t)) }()
		synctest.Wait()
		go func() {
			_, err := d.Observe(ctx, proof.Token, d.binding, func(context.Context) error {
				t.Error("stale queued capture ran")
				return nil
			})
			queued <- err
		}()
		synctest.Wait()
		if len(queued) != 0 {
			t.Fatal("requests bypassed the driver's gate")
		}
		handoff := d.startTransfer(ctx, manual(1))
		synctest.Wait()
		if len(queued) != 2 || len(handoff) != 0 {
			t.Fatalf("queued completions=%d grants=%d", len(queued), len(handoff))
		}
		for range 2 {
			if err := <-queued; err == nil {
				t.Fatal("revoked request succeeded")
			}
		}
		d.gate <- struct{}{}
		result := <-handoff
		if result.err != nil {
			t.Fatal(result.err)
		}
		returned := d.transfer(t, handback(result.grant))
		d.observe(t, returned)
		if err := d.Apply(ctx, proof, d.binding, failRun(t)); !errors.Is(err, control.ErrControlDenied) {
			t.Fatalf("old epoch survived a complete handback: %v", err)
		}
	})
}

func TestStrictPhysicalInputPreemptsConcurrentHandback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		var stops atomic.Int32
		confirm := make(chan struct{})
		d := newDesktop(t, true, func(context.Context) error {
			if stops.Add(1) == 2 {
				<-confirm
			}
			return nil
		})
		grant := d.transfer(t, manual(1))
		handoff := d.startTransfer(ctx, handback(grant))
		synctest.Wait()
		physical := make(chan error, 1)
		go func() { physical <- d.PhysicalTakeover(ctx) }()
		synctest.Wait()
		if len(physical) != 0 {
			t.Fatal("physical takeover acknowledged before release")
		}
		close(confirm)
		if err := <-physical; err != nil {
			t.Fatal(err)
		}
		result := <-handoff
		if !errors.Is(result.err, control.ErrControlDenied) || result.grant.Token != "" || stops.Load() != 2 {
			t.Fatalf("handback=%v release count=%d", result.err, stops.Load())
		}
		d.state(t, "manual", 3, true)
		d.denied(t, control.Handoff{Owner: "agent", ExpectedEpoch: 3, Authorized: true, Token: grant.Token})
		claimed := d.transfer(t, manual(3))
		d.transfer(t, handback(claimed))
		if err := d.PhysicalTakeover(ctx); err != nil {
			t.Fatal(err)
		}
		d.state(t, "manual", 6, true)
		d.transfer(t, manual(6))
	})
}

func TestStrictEmergencyTimeoutPreventsPendingGrant(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		confirm := make(chan struct{})
		d := newDesktop(t, true, func(context.Context) error { <-confirm; return nil })
		claim := d.startTransfer(t.Context(), manual(1))
		synctest.Wait()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := d.PhysicalTakeover(ctx); !errors.Is(err, control.ErrFrozen) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("emergency stop timeout: %v", err)
		}
		close(confirm)
		if result := <-claim; !errors.Is(result.err, control.ErrFrozen) || result.grant.Token != "" {
			t.Fatalf("claim after emergency timeout: %v", result.err)
		}
	})
}

func TestStrictStopFailuresPermanentlyFreezeInput(t *testing.T) {
	failure := errors.New("key release unconfirmed")
	for _, scenario := range []string{"release", "drain timeout", "late successful release"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				confirm := make(chan struct{})
				d := newDesktop(t, true, func(context.Context) error {
					if scenario == "release" {
						return failure
					}
					<-confirm
					return nil
				})
				proof := d.observe(t, d.agent)
				if scenario == "drain timeout" {
					<-d.gate
				}
				g, err := d.TransferStrict(ctx, manual(1))
				cause := context.DeadlineExceeded
				if scenario == "release" {
					cause = failure
				}
				if g.Token != "" || !errors.Is(err, control.ErrFrozen) || !errors.Is(err, cause) {
					t.Fatalf("stop failure: %v", err)
				}
				if scenario == "drain timeout" {
					d.gate <- struct{}{}
				}
				close(confirm)
				synctest.Wait()
				if len(d.gate) != 1 {
					t.Fatal("driver gate leaked")
				}
				d.RLock()
				frozen := d.FrozenLocked()
				d.RUnlock()
				_, observationErr := d.Observe(t.Context(), proof.Token, d.binding, nil)
				_, claimErr := d.TransferStrict(t.Context(), manual(1))
				for _, err := range []error{frozen, observationErr, claimErr, d.PhysicalTakeover(t.Context()), d.Apply(t.Context(), proof, d.binding, failRun(t))} {
					if !errors.Is(err, control.ErrFrozen) || !errors.Is(err, cause) {
						t.Fatalf("lost freeze or cleanup failure: %v", err)
					}
				}
			})
		})
	}
}
