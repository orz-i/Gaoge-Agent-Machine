package hostdesktop

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/desktop"
)

// Exercise the same activity predicate used by both native listeners. A direct
// PhysicalTakeover call would skip the part that decides to ignore the event.
func TestStrictHostActivityBeforeFirstDispatch(t *testing.T) {
	for _, owner := range []string{"agent", "manual"} {
		for _, phase := range []string{"queued", "first_focus"} {
			t.Run(owner+"/"+phase, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					activityBeforeSend(t, owner, phase)
				})
			})
		}
	}
}

func activityBeforeSend(t *testing.T, owner, phase string) {
	ctx := t.Context()
	f := newHostFixture()
	resume := make(chan struct{})
	if phase == "first_focus" {
		f.onCheck = func(ctx context.Context, check int32) {
			if check == 1 {
				select {
				case <-ctx.Done():
				case <-resume:
				}
			}
		}
	}
	s, state := f.start(t, f.options(t, v1.DesktopPolicyShared))
	if owner == "manual" {
		grant, err := s.Control(ctx, v1.DesktopStrictControl{Owner: owner, ExpectedEpoch: 1}, true)
		if err != nil {
			t.Fatal(err)
		}
		state.ControlEpoch, state.Control.Token = grant.ControlEpoch, grant.Token
	}
	before := f.releases.Load()
	a := fixtureFrameAction(t, s, state)
	if phase == "queued" {
		<-f.host.gate
	}
	result := make(chan error, 1)
	go func() {
		_, err := s.Action(ctx, a)
		result <- err
	}()
	synctest.Wait()
	if s.Current(a.ObservationID) || f.injections.Load() != 0 || (f.checks.Load() == 1) != (phase == "first_focus") {
		t.Error("action did not stop at the intended point after consuming the frame")
	}
	activity := make(chan error, 1)
	go func() {
		if f.host.isAgentActivelyControlling() {
			activity <- f.host.SetControlOwner("manual")
			return
		}
		activity <- nil
	}()
	synctest.Wait()
	if phase == "queued" {
		f.host.gate <- struct{}{}
	}
	close(resume)
	if err := <-activity; err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, desktop.ErrNotDelivered) || errors.Is(err, desktop.ErrOutcomeUnknown) || f.injections.Load() != 0 {
		t.Fatalf("physical activity missed, injections=%d, err=%v", f.injections.Load(), err)
	}
	info := s.Info()
	if f.releases.Load() != before+1 || info.ControlOwner != "manual" || info.ControlEpoch != state.ControlEpoch+1 || !info.ObservationNeeded {
		t.Fatalf("local takeover did not release the old grant, state=%+v", info)
	}
	if f.host.isAgentActivelyControlling() {
		t.Fatal("further activity would repeatedly revoke unclaimed manual control")
	}
	if _, err := s.Action(ctx, a); !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("previous credential accepted after local takeover, err=%v", err)
	}
}
