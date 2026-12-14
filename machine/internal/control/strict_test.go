package control_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/lifecycle"
)

type desktop struct {
	control.Lease
	gate   chan struct{}
	events control.EventHub[string]
	view   string // guarded by Lease
	agent  control.Grant
}

func newDesktop(t *testing.T, shared bool, stop func(context.Context) error) *desktop {
	t.Helper()
	d := &desktop{gate: make(chan struct{}, 1), view: "session/display/800x600/window-1"}
	d.gate <- struct{}{}
	if stop == nil {
		stop = func(context.Context) error { return nil }
	}
	grant, err := d.InitStrict(t.Context(), control.StrictOptions{
		Gate: d.gate, Stop: stop, Notify: d.events.NotifyState, AllowPhysical: shared,
	})
	if err != nil {
		t.Fatal(err)
	}
	d.agent = grant
	return d
}

func (d *desktop) binding() (string, error) { return d.view, nil }

func (d *desktop) observe(t *testing.T, g control.Grant) control.Proof {
	t.Helper()
	id, err := d.Observe(t.Context(), g.Token, d.binding, func(context.Context) error { return nil })
	if err != nil || id == "" {
		t.Fatalf("observation failed: %v", err)
	}
	return control.Proof{Token: g.Token, ExpectedEpoch: g.Epoch, ObservationID: id}
}

func (d *desktop) state(t *testing.T, wantOwner string, wantEpoch uint64, wantObservation bool) {
	t.Helper()
	d.RLock()
	defer d.RUnlock()
	owner, epoch, needed := d.StateLocked()
	if owner != wantOwner || epoch != wantEpoch || needed != wantObservation {
		t.Fatalf("owner=%q epoch=%d observationNeeded=%v, want %q %d %v", owner, epoch, needed, wantOwner, wantEpoch, wantObservation)
	}
}

func manual(epoch uint64) control.Handoff {
	return control.Handoff{Owner: "manual", ExpectedEpoch: epoch, Authorized: true}
}

func handback(g control.Grant) control.Handoff {
	return control.Handoff{Owner: "agent", ExpectedEpoch: g.Epoch, Token: g.Token, Authorized: true}
}

func (d *desktop) transfer(t *testing.T, req control.Handoff) control.Grant {
	t.Helper()
	g, err := d.TransferStrict(t.Context(), req)
	if err != nil || g.Owner != req.Owner || g.Epoch != req.ExpectedEpoch+1 || g.Token == "" || g.Token == req.Token || g.Token == d.agent.Token {
		t.Fatalf("invalid grant for %s after epoch %d: %v", req.Owner, req.ExpectedEpoch, err)
	}
	d.state(t, g.Owner, g.Epoch, true)
	return g
}

func failRun(t *testing.T) func(context.Context, control.Dispatch) error {
	return func(context.Context, control.Dispatch) error {
		t.Error("rejected request reached the driver")
		return nil
	}
}

func TestStrictAndLegacyLeasesRejectCrossProtocolUse(t *testing.T) {
	ctx := t.Context()
	var legacy control.Lease
	if _, err := legacy.TransferStrict(ctx, manual(1)); !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("strict claim on legacy session: %v", err)
	}
	if err := legacy.Apply(ctx, control.Proof{}, nil, failRun(t)); !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("strict write on legacy session: %v", err)
	}
	if _, err := legacy.InitStrict(ctx, control.StrictOptions{}); err == nil {
		t.Fatal("initialized without a gate or stop confirmation")
	}
	d := newDesktop(t, false, nil)
	if _, err := d.InitStrict(ctx, control.StrictOptions{Gate: d.gate, Stop: func(context.Context) error { return nil }}); err == nil {
		t.Fatal("reinitialization bypassed token rotation")
	}
	if err := d.Transfer(ctx, "desktop", "manual", nil, nil); !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("legacy transfer on strict session: %v", err)
	}
	d.Lock()
	ack := d.AcknowledgeLocked(1)
	err := d.CheckLocked("agent", false, nil, control.Errors{})
	d.Unlock()
	if ack || !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("accepted legacy acknowledgment or input: %t %v", ack, err)
	}
	d.state(t, "agent", 1, true)

	// Legacy same-owner transfers are idempotent. A cleanup error still
	// transfers ownership, and manual observations never clear handback.
	failure := errors.New("release failed")
	err = legacy.Transfer(ctx, "desktop", "manual", func() error { return failure }, func() {})
	if !errors.Is(err, failure) || legacy.Owner() != "manual" {
		t.Fatalf("legacy release: %v, owner %s", err, legacy.Owner())
	}
	if err = legacy.Transfer(ctx, "desktop", "manual", nil, nil); err != nil {
		t.Fatal(err)
	}
	legacy.Lock()
	defer legacy.Unlock()
	if legacy.EpochLocked() != 2 || legacy.AcknowledgeLocked(2) {
		t.Fatal("legacy manual observation or same-owner transfer changed the fence")
	}
}

func TestStrictBothOwnersNeedOneFreshBoundObservationPerWrite(t *testing.T) {
	d := newDesktop(t, false, nil)
	other := newDesktop(t, false, nil)
	ctx := t.Context()
	_, events := d.events.Subscribe(ctx, ctx)
	if d.agent.Owner != "agent" || d.agent.Epoch != 1 || d.agent.Token == "" || d.agent.Token == other.agent.Token {
		t.Fatal("invalid or shared initial grant")
	}
	for _, token := range []string{"", other.agent.Token} {
		if id, err := d.Observe(ctx, token, d.binding, nil); id != "" || !errors.Is(err, control.ErrControlDenied) {
			t.Fatalf("invalid observation credential accepted: %v", err)
		}
	}
	grant := d.agent
	for range 2 {
		d.state(t, grant.Owner, grant.Epoch, true)
		missing := control.Proof{Token: grant.Token, ExpectedEpoch: grant.Epoch}
		if err := d.Apply(ctx, missing, d.binding, failRun(t)); !errors.Is(err, control.ErrStaleObservation) {
			t.Fatalf("%s acted before observing: %v", grant.Owner, err)
		}
		old := d.observe(t, grant)
		p := d.observe(t, grant)
		if old.ObservationID == p.ObservationID {
			t.Fatal("observation identifier reused")
		}
		select {
		case <-events:
		default:
			t.Fatal("missing observation notification")
		}
		for _, invalid := range []control.Proof{
			old, missing,
			{Token: other.agent.Token, ExpectedEpoch: grant.Epoch, ObservationID: p.ObservationID},
			{Token: grant.Token, ExpectedEpoch: grant.Epoch - 1, ObservationID: p.ObservationID},
		} {
			if err := d.Apply(ctx, invalid, d.binding, failRun(t)); err == nil {
				t.Fatal("accepted stale or cross-session proof")
			}
		}
		invalidAction := errors.New("action or parameters outside bound")
		err := d.Apply(ctx, p, func() (string, error) { return "", invalidAction }, failRun(t))
		if !errors.Is(err, invalidAction) {
			t.Fatalf("bound rejection: %v", err)
		}
		d.state(t, grant.Owner, grant.Epoch, false)
		failure := errors.New("reply lost after input")
		err = d.Apply(ctx, p, d.binding, func(_ context.Context, dispatch control.Dispatch) error {
			return dispatch(func() error { return failure })
		})
		if !errors.Is(err, failure) {
			t.Fatalf("dispatch error lost: %v", err)
		}
		d.state(t, grant.Owner, grant.Epoch, true)
		select {
		case <-events:
		default:
			t.Fatal("missing consumption notification")
		}
		if err := d.Apply(ctx, p, d.binding, failRun(t)); !errors.Is(err, control.ErrStaleObservation) {
			t.Fatalf("replayed failed write: %v", err)
		}
		if grant.Owner == "agent" {
			grant = d.transfer(t, manual(1))
		}
	}
	returned := d.transfer(t, handback(grant))
	err := d.Apply(ctx, control.Proof{Token: returned.Token, ExpectedEpoch: returned.Epoch}, d.binding, failRun(t))
	if !errors.Is(err, control.ErrStaleObservation) {
		t.Fatalf("handback skipped observation: %v", err)
	}
}

func TestStrictSimultaneousWritesConsumeExactlyOnce(t *testing.T) {
	d := newDesktop(t, false, nil)
	p := d.observe(t, d.agent)
	start := make(chan struct{})
	var attempts, successes atomic.Int32
	var workers sync.WaitGroup
	for range 24 {
		workers.Go(func() {
			<-start
			err := d.Apply(t.Context(), p, d.binding, func(_ context.Context, dispatch control.Dispatch) error {
				return dispatch(func() error { attempts.Add(1); return nil })
			})
			if err == nil {
				successes.Add(1)
			} else if !errors.Is(err, control.ErrStaleObservation) {
				t.Errorf("duplicate request: %v", err)
			}
		})
	}
	close(start)
	workers.Wait()
	if attempts.Load() != 1 || successes.Load() != 1 {
		t.Fatalf("dispatched=%d succeeded=%d", attempts.Load(), successes.Load())
	}
}

func TestStrictClosedLifetimeNeverDispatchesOrGrants(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	gate := make(chan struct{}, 1)
	gate <- struct{}{}
	var l control.Lease
	grant, err := l.InitStrict(ctx, control.StrictOptions{Gate: gate, Stop: func(context.Context) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, err := l.Observe(t.Context(), grant.Token, nil, nil); !errors.Is(err, lifecycle.ErrClosed) {
		t.Fatalf("observation after close: %v", err)
	}
	if _, err := l.TransferStrict(t.Context(), manual(1)); !errors.Is(err, lifecycle.ErrClosed) {
		t.Fatalf("transfer after close: %v", err)
	}
}
