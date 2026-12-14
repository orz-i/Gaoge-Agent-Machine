package app

import (
	"encoding/json"
	"image"
	"net/http"
	"strings"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func (f *desktopHarness) frameCommand(t *testing.T) DesktopCommand {
	t.Helper()
	s := controllerSnapshot(t, f.Controller)
	return DesktopCommand{Target: s.Target(), Generation: s.Desktop.Generation, FrameVersion: s.Desktop.FrameVersion}
}

func (f *desktopHarness) rejectInput(t *testing.T, cmd DesktopCommand, input DesktopInput) {
	t.Helper()
	if f.ApplyDesktop(cmd, input) == nil {
		t.Fatal("accepted stale or unsupported input")
	}
}

func (f *desktopHarness) openManual(t *testing.T) {
	t.Helper()
	f.SelectMachine("m-1")
	f.apply(t, "discover")
	f.apply(t, "open")
	f.reject(t, "preview", "")
	f.send(t, f.command(t, "manual"), fixtureApproval)
}

func manualBinding(t *testing.T) ([]desktopStep, v1.DesktopDiscovery) {
	t.Helper()
	d, s := desktopBinding("isolated")
	s.Bound.Actions = append(s.Bound.Actions, v1.DesktopActionSpec{Kind: "type"})
	d.Capabilities[0] = *s.Bound
	steps := append(desktopOpening(t, d, s), transferStep(t, "manual", 1, desktopManual))
	s.Control, s.ControlEpoch, s.ControlOwner = v1.DesktopControl{Mode: "manual"}, 2, "manual"
	d.Desktops = []v1.DesktopSession{s}
	return steps, d
}

func manualReceipt(delivery string) v1.DesktopActionResult {
	return v1.DesktopActionResult{
		OK: true, Delivery: delivery, Retry: new(false), Method: "input", ControlOwner: "manual", ControlEpoch: 2,
		ObservationNeeded: true, DisplayID: "right", Width: 800, Height: 600,
	}
}

func TestDesktopManualConsumedFrameAndSnapshotPrivacy(t *testing.T) {
	steps, _ := manualBinding(t)
	started, release := make(chan struct{}), make(chan struct{})
	action := desktopStep{desktopAction, func(w http.ResponseWriter, r *http.Request) {
		var a v1.DesktopStrictAction
		if json.NewDecoder(r.Body).Decode(&a) != nil || a.ControlToken != desktopManual || a.ExpectedEpoch != 2 ||
			a.ObservationID != "observation-secret-2" || a.Kind != "click" || a.Button != "left" || a.CoordSpace != "frame" ||
			a.X == nil || *a.X != 0 || a.Y == nil || *a.Y != 599 {
			t.Error("wrong action, credential, or observation")
		}
		close(started)
		select {
		case <-release:
		case <-r.Context().Done():
			t.Error("hiding a frame interrupted the write")
		}
		encodeFixture(t, w, manualReceipt("unverified"))
	}}
	steps = append(steps, numberedFrame(t, desktopManual, "observation-secret-1"), numberedFrame(t, desktopManual, "observation-secret-2"), action,
		numberedFrame(t, desktopManual, "observation-secret-3"), transferStep(t, "agent", 2, "next-token"), desktopJSON(t, desktopClose, 204, nil))
	f := desktopFixture(t, steps...)
	f.openManual(t)
	input := DesktopInput{Kind: "click", Pixel: &image.Point{X: 0, Y: 599}}
	f.rejectInput(t, f.frameCommand(t), input)
	f.apply(t, "screenshot")
	old := f.frameCommand(t)
	f.HideDesktop()
	f.rejectInput(t, old, input)
	if !f.apply(t, "screenshot").CanApply() {
		t.Fatal("expected valid manual frame")
	}
	cmd := f.frameCommand(t)
	f.rejectInput(t, old, input)
	old.Generation = cmd.Generation
	f.rejectInput(t, old, input)
	old = cmd
	old.Target.Selection++
	f.rejectInput(t, old, input)
	for _, bad := range []DesktopInput{
		{Kind: "click"},
		{Kind: "click", Pixel: &image.Point{X: 800}},
		{Kind: "click", Pixel: &image.Point{Y: -1}},
		{Kind: "type"},
		{Kind: "type", Text: strings.Repeat("字", 1366)},
		{Kind: "type", Text: "invalid\x00text"},
		{Kind: "key", Key: "escape"},
		{Kind: "key", Key: "ctrl+s"},
		{Kind: "key", Key: "enter", Text: "private-field"},
	} {
		f.rejectInput(t, cmd, bad)
	}
	if err := f.ApplyDesktop(cmd, input); err != nil {
		t.Fatal(err)
	}
	input.Pixel.X = 400
	await(t, started)
	pending := controllerSnapshot(t, f.Controller)
	assertNoDesktopSecrets(t, pending)
	if pending.Desktop.Frame != nil || pending.Desktop.FrameVersion != 0 || !pending.Desktop.Action.Busy {
		t.Error("consumed frame visible during write")
	}
	f.rejectInput(t, cmd, input)
	f.HideDesktop()
	close(release)
	f.WaitDesktop()
	s := controllerSnapshot(t, f.Controller).Desktop
	if !strings.Contains(s.Action.Message, "未核实") || !s.Active.NeedsObservation || s.Frame != nil {
		t.Fatal("unverified write falsely confirmed or frame retained")
	}
	f.rejectInput(t, cmd, input)
	f.apply(t, "screenshot")
	cmd = f.frameCommand(t)
	if returned := f.send(t, f.command(t, "agent"), fixtureApproval); returned.Frame != nil || returned.CanPreview() {
		t.Fatal("preview survived handback")
	}
	f.rejectInput(t, cmd, input)
}

func TestDesktopActionDeliveryAndNoReplay(t *testing.T) {
	for _, tc := range []struct {
		name, delivery string
		status         int
		body           any
	}{
		{"verified", "verified", 200, manualReceipt("verified")},
		{"denied", "not_delivered", 409, v1.Error{Code: "observation_required", Message: "private-field", Retry: new(false), Delivery: "not_delivered"}},
		{"unknown", "outcome_unknown", 503, v1.Error{Code: "outcome_unknown", Message: "private-field", Retry: new(false)}},
		{"ambiguous", "outcome_unknown", 403, v1.Error{Code: "denied", Message: "private-field"}},
		{"legacy", "outcome_unknown", 204, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps, listing := manualBinding(t)
			steps = append(steps, desktopFrame(t, desktopManual), desktopJSON(t, desktopAction, tc.status, tc.body),
				desktopJSON(t, desktopList, 200, listing), desktopJSON(t, desktopClose, 204, nil))
			f := desktopFixture(t, steps...)
			f.openManual(t)
			f.apply(t, "screenshot")
			cmd := f.frameCommand(t)
			input := DesktopInput{Kind: "type", Text: "private-field"}
			if err := f.ApplyDesktop(cmd, input); err != nil {
				t.Fatal(err)
			}
			f.WaitDesktop()
			s := controllerSnapshot(t, f.Controller)
			assertNoDesktopSecrets(t, s)
			d := s.Desktop
			if d.Action.Details != tc.delivery || d.NeedsRefresh != (tc.status != 200) || d.Frame != nil || d.CanApply() {
				t.Fatal("unsafe action classification or frame reuse")
			}
			f.rejectInput(t, cmd, input)
			f.rejectInput(t, f.frameCommand(t), input)
			f.apply(t, "refresh")
			f.rejectInput(t, f.frameCommand(t), input)
		})
	}
}

func TestDesktopContinuousPreviewCannotWriteOrOutliveStop(t *testing.T) {
	steps, listing := manualBinding(t)
	listing.Desktops[0].ControlEpoch = 3
	started := make(chan struct{})
	pending := desktopStep{desktopScreenshot, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
			t.Error("stop did not cancel live observation")
		}
	}}
	steps = append(steps, desktopFrame(t, desktopManual), pending, desktopJSON(t, desktopList, 200, listing),
		transferStep(t, "manual", 3, "reclaimed-token"), desktopJSON(t, desktopClose, 204, nil))
	f := desktopFixture(t, steps...)
	f.openManual(t)
	live := f.apply(t, "preview")
	if !live.Previewing || live.Frame == nil || live.CanApply() {
		t.Fatal("invalid preview state")
	}
	cmd := f.frameCommand(t)
	f.rejectInput(t, cmd, DesktopInput{Kind: "key", Key: "enter"})
	f.reject(t, "preview", "")
	f.reject(t, "screenshot", "")
	cmd.Kind = "preview"
	if err := f.ManageDesktop(cmd, ""); err != nil {
		t.Fatal(err)
	}
	await(t, started)
	f.HideDesktop()
	f.WaitDesktop()
	s := controllerSnapshot(t, f.Controller).Desktop
	if s.Previewing || s.Frame != nil || s.Action.Busy || s.CanPreview() || s.CanApply() || f.ManageDesktop(cmd, "") == nil {
		t.Fatal("live capture survived stop")
	}
	if !s.NeedsRefresh || s.HasLease || s.CanTransfer("agent") {
		t.Fatal("interrupted manual request retained control")
	}
	f.reject(t, "screenshot", "")
	f.reject(t, "agent", fixtureApproval)
	if current := f.apply(t, "refresh"); current.HasLease || current.CanObserve() || current.Active.Epoch != 3 {
		t.Fatal("refresh restored disconnected manual rights")
	}
	if got := f.send(t, f.command(t, "manual"), fixtureApproval); !got.CanPreview() || got.CanApply() {
		t.Fatal("manual reclaim did not require a fresh frame")
	}
}

func TestDesktopInteractivePreviewAndInputScope(t *testing.T) {
	for _, policy := range []string{"read_only", "shared"} {
		t.Run(policy, func(t *testing.T) {
			d, s := desktopBinding(policy)
			if policy == "shared" {
				s.Bound.Actions = []v1.DesktopActionSpec{{Kind: "type"}}
				d.Capabilities[0] = *s.Bound
				s.Control = v1.DesktopControl{Mode: "agent", Token: desktopAgent}
				s.ControlOwner, s.ControlEpoch, s.ObservationNeeded = "agent", 1, true
			}
			steps := desktopOpening(t, d, s)
			if policy == "shared" {
				steps = append(steps, transferStep(t, "manual", 1, desktopManual), desktopFrame(t, desktopManual))
			} else {
				steps = append(steps, desktopFrame(t, ""))
			}
			f := desktopFixture(t, append(steps, desktopJSON(t, desktopClose, 204, nil))...)
			f.SelectMachine("m-1")
			f.apply(t, "discover")
			cmd := f.command(t, "open")
			cmd.DisplayID = "right"
			f.send(t, cmd, "")
			if policy == "shared" {
				f.send(t, f.command(t, "manual"), fixtureApproval)
				f.reject(t, "preview", "")
				if got := f.apply(t, "screenshot"); got.Frame == nil || got.CanApply() || got.CanPreview() {
					t.Fatal("interactive binding allowed private actions")
				}
			} else if got := f.apply(t, "preview"); !got.Previewing || got.Frame == nil || got.HasLease || got.CanApply() {
				t.Fatal("incorrect read-only preview")
			}
			f.rejectInput(t, f.frameCommand(t), DesktopInput{Kind: "type", Text: "private-field"})
			f.HideDesktop()
		})
	}
}

func TestDesktopActionInterruptedBySelectionReleasesVerifiedHandle(t *testing.T) {
	steps, _ := manualBinding(t)
	started := make(chan struct{})
	action := desktopStep{desktopAction, func(w http.ResponseWriter, r *http.Request) {
		var a v1.DesktopStrictAction
		if json.NewDecoder(r.Body).Decode(&a) != nil || a.Kind != "key" || a.Key != "enter" {
			t.Error("expected single key")
		}
		close(started)
		select {
		case <-r.Context().Done():
		case <-time.After(3 * time.Second):
			t.Error("selection did not cancel pending action")
		}
	}}
	f := desktopFixture(t, append(steps, desktopFrame(t, desktopManual), action, desktopJSON(t, desktopClose, 204, nil))...)
	f.openManual(t)
	f.apply(t, "screenshot")
	cmd := f.frameCommand(t)
	input := DesktopInput{Kind: "key", Key: "enter"}
	if err := f.ApplyDesktop(cmd, input); err != nil {
		t.Fatal(err)
	}
	await(t, started)
	f.SelectMachine("m-2")
	f.WaitDesktop()
	f.SelectMachine("m-1")
	f.rejectInput(t, cmd, input)
	if s := controllerSnapshot(t, f.Controller).Desktop; s.Frame != nil || s.HasLease || s.Active.ID != "" {
		t.Fatal("selection retained interrupted session")
	}
}

func TestDesktopExpiryClearsManualFrame(t *testing.T) {
	d, s := desktopBinding("isolated")
	s.ExpiresAt = time.Now().Add(2 * time.Second).UTC().Format(time.RFC3339Nano)
	f := desktopFixture(t, append(desktopOpening(t, d, s), transferStep(t, "manual", 1, desktopManual), desktopFrame(t, desktopManual))...)
	f.openManual(t)
	if !f.apply(t, "screenshot").CanApply() {
		t.Fatal("missing valid frame before expiry")
	}
	cmd := f.frameCommand(t)
	expired := waitSnapshot(t, f.states, func(s Snapshot) bool { return strings.Contains(s.Desktop.Action.Message, "已到期") })
	if expired.Desktop.HasLease || expired.Desktop.Active.ID != "" || expired.Desktop.Frame != nil || expired.Desktop.FrameVersion != 0 {
		t.Fatal("expiry retained the session or preview")
	}
	f.rejectInput(t, cmd, DesktopInput{Kind: "key", Key: "enter"})
}
