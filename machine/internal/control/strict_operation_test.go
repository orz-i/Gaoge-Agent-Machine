package control_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
)

func (d *desktop) replaceTarget() {
	d.Lock()
	d.view = "session/display/800x600/window-2"
	d.Unlock()
}

func TestStrictBindingCheckedDuringCaptureAtAdmissionAndEveryBatch(t *testing.T) {
	ctx := t.Context()
	d := newDesktop(t, false, nil)
	failed := errors.New("capture failed")
	id, err := d.Observe(ctx, d.agent.Token, d.binding, func(context.Context) error { return failed })
	if id != "" || !errors.Is(err, failed) {
		t.Fatalf("capture failure: %v", err)
	}
	id, err = d.Observe(ctx, d.agent.Token, d.binding, func(context.Context) error {
		d.replaceTarget()
		return nil
	})
	if id != "" || !errors.Is(err, control.ErrStaleObservation) {
		t.Fatalf("committed a capture of the previous window: %v", err)
	}
	d.state(t, "agent", 1, true)
	for _, current := range []string{"", "session/display/1600x1200/window-2", "replacement-instance/display/800x600/window-2"} {
		p := d.observe(t, d.agent)
		binding := func() (string, error) { return current, nil }
		if err := d.Apply(ctx, p, binding, failRun(t)); !errors.Is(err, control.ErrStaleObservation) {
			t.Fatalf("accepted binding %q: %v", current, err)
		}
		if err := d.Apply(ctx, p, d.binding, failRun(t)); !errors.Is(err, control.ErrStaleObservation) {
			t.Fatalf("restoring geometry revived an expired ID: %v", err)
		}
	}
	var batches int
	err = d.Apply(ctx, d.observe(t, d.agent), d.binding, func(_ context.Context, dispatch control.Dispatch) error {
		batch := func() error { batches++; return nil }
		if err := dispatch(batch); err != nil {
			return err
		}
		d.Lock()
		d.view = "session/display/800x600/window-3"
		d.Unlock()
		return dispatch(batch)
	})
	if !errors.Is(err, control.ErrStaleObservation) || batches != 1 {
		t.Fatalf("window replacement between batches: error=%v dispatched=%d", err, batches)
	}
	d.state(t, "agent", 1, true)
}

func TestStrictQueueRechecksBindingAndCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newDesktop(t, false, nil)
		for _, cancelWait := range []bool{true, false} {
			ctx, cancel := context.WithCancel(t.Context())
			proof := d.observe(t, d.agent)
			<-d.gate
			result := make(chan error, 1)
			go func() { result <- d.Apply(ctx, proof, d.binding, failRun(t)) }()
			synctest.Wait()
			d.state(t, "agent", 1, true)
			if cancelWait {
				cancel()
				if err := <-result; !errors.Is(err, context.Canceled) {
					t.Fatalf("queued cancellation: %v", err)
				}
				d.gate <- struct{}{}
			} else {
				d.replaceTarget()
				d.gate <- struct{}{}
				if err := <-result; !errors.Is(err, control.ErrStaleObservation) {
					t.Fatalf("changed target in queue: %v", err)
				}
				cancel()
			}
			if err := d.Apply(t.Context(), proof, d.binding, failRun(t)); !errors.Is(err, control.ErrStaleObservation) {
				t.Fatalf("replayed queued request: %v", err)
			}
		}
	})
}

func TestStrictNewFrameSupersedesAdmittedWriteBeforeGate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &desktop{view: "window", gate: make(chan struct{}, 1)}
		d.gate <- struct{}{}
		resume := make(chan struct{})
		notify := func() {
			d.RLock()
			_, _, consumed := d.StateLocked()
			d.RUnlock()
			if consumed {
				<-resume // let a fresh capture get the gate first
			}
		}
		grant, err := d.InitStrict(t.Context(), control.StrictOptions{
			Gate: d.gate, Stop: func(context.Context) error { return nil }, Notify: notify,
		})
		if err != nil {
			t.Fatal(err)
		}
		first := d.observe(t, grant)
		result := make(chan error, 1)
		go func() { result <- d.Apply(t.Context(), first, d.binding, failRun(t)) }()
		synctest.Wait()
		d.state(t, "agent", 1, true)
		latest := d.observe(t, grant)
		close(resume)
		if err := <-result; !errors.Is(err, control.ErrStaleObservation) {
			t.Fatalf("superseded input: %v", err)
		}
		err = d.Apply(t.Context(), latest, d.binding, func(_ context.Context, dispatch control.Dispatch) error {
			return dispatch(func() error { return nil })
		})
		if err != nil {
			t.Fatalf("fresh capture lost: %v", err)
		}
	})
}

func TestStrictLateCaptureCannotRestoreWriteAccess(t *testing.T) {
	for _, scenario := range []string{"takeover", "lock and unlock", "observation consumed", "request canceled"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d := newDesktop(t, false, nil)
				p := d.observe(t, d.agent)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				finish := make(chan struct{})
				captured := make(chan error, 1)
				go func() {
					id, err := d.Observe(ctx, d.agent.Token, d.binding, func(op context.Context) error {
						<-finish
						if op.Err() == nil {
							t.Error("capture never received cancellation")
						}
						return nil // driver succeeded too late
					})
					if id != "" {
						t.Error("published a late frame")
					}
					captured <- err
				}()
				synctest.Wait()
				var handoff <-chan transferResult
				var action chan error
				switch scenario {
				case "takeover":
					handoff = d.startTransfer(t.Context(), manual(1))
				case "lock and unlock":
					d.Lock()
					d.RequireObservationLocked(true)
					d.Unlock()
				case "observation consumed":
					action = make(chan error, 1)
					go func() {
						action <- d.Apply(t.Context(), p, d.binding, func(_ context.Context, dispatch control.Dispatch) error {
							return dispatch(func() error { return nil })
						})
					}()
				case "request canceled":
					cancel()
				}
				synctest.Wait()
				close(finish)
				if err := <-captured; err == nil {
					t.Fatal("late capture acknowledged")
				}
				if handoff != nil {
					if result := <-handoff; result.err != nil {
						t.Fatal(result.err)
					}
					d.state(t, "manual", 2, true)
					return
				}
				if action != nil {
					if err := <-action; err != nil {
						t.Fatal(err)
					}
				}
				// Canceling only the new capture preserves the last good ID.
				d.state(t, "agent", 1, scenario != "request canceled")
			})
		})
	}
}

func TestStrictActiveInputInheritsCallerAndFencesLateDispatch(t *testing.T) {
	type key struct{}
	d := newDesktop(t, false, nil)
	ctx, cancel := context.WithTimeout(context.WithValue(t.Context(), key{}, "request"), time.Minute)
	defer cancel()
	want, _ := ctx.Deadline()
	var saved control.Dispatch
	err := d.Apply(ctx, d.observe(t, d.agent), d.binding, func(op context.Context, dispatch control.Dispatch) error {
		if got, ok := op.Deadline(); !ok || !got.Equal(want) || op.Value(key{}) != "request" {
			t.Fatal("lost request values or deadline")
		}
		saved = dispatch
		cancel()
		if !errors.Is(op.Err(), context.Canceled) {
			t.Fatal("caller cancellation was not synchronous")
		}
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("late input success: %v", err)
	}
	if err := saved(func() error { t.Error("dispatch escaped the operation"); return nil }); err == nil {
		t.Fatal("accepted late dispatch")
	}
}
