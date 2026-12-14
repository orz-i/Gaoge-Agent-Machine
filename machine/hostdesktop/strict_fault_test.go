package hostdesktop

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/desktop"
)

func TestStrictHostDiscoveryAndAdmission(t *testing.T) {
	ctx := t.Context()
	f := newHostFixture()
	for _, p := range []*strictPlatform{nil, &f.platform} {
		empty, err := p.discover(ctx, func(string) bool { return false })
		if err != nil || empty.Validate() != nil || empty.Displays == nil || len(empty.Capabilities) != 0 || len(f.needs) != 0 {
			t.Fatalf("denied discovery: %+v, %v", empty, err)
		}
	}
	var unsupported *strictPlatform
	if _, _, err := unsupported.start(ctx, desktop.Options{}); !errors.Is(err, ErrHostDesktopUnsupported) || !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Fatalf("unsupported: %v", err)
	}
	f.status.tree, f.status.shared = false, false
	d, err := f.platform.discover(ctx, func(use string) bool { return use != v1.DesktopPolicyShared })
	if err != nil || len(d.Capabilities) != 1 || f.needs[0].shared || d.Capabilities[0].Observes(v1.DesktopObservationTree) || d.Capabilities[0].InputPolicy != v1.DesktopPolicyReadOnly {
		t.Fatalf("inaccurate offer: %+v, %v", d, err)
	}
	f.status.tree, f.status.shared = true, true
	opts := f.options(t, v1.DesktopPolicyShared)
	for _, mutate := range []func(*desktop.Options){
		func(o *desktop.Options) { o.Info.MachineID = "foreign" },
		func(o *desktop.Options) { o.Request.Require.InputPolicy = v1.DesktopPolicyIsolated },
		func(o *desktop.Options) { o.Request.DisplayID = "" },
		func(o *desktop.Options) {
			o.Request.Require.Actions = []v1.DesktopActionSpec{{Kind: "key", Key: "f12"}}
		},
		func(o *desktop.Options) { o.Reauthorize = nil },
		func(o *desktop.Options) {
			o.Reauthorize = func(context.Context) error { return control.ErrControlDenied }
		},
	} {
		candidate := opts
		mutate(&candidate)
		if _, _, err := f.platform.start(ctx, candidate); err == nil {
			t.Fatal("invalid admission accepted")
		}
	}
	if len(f.needs) != 2 || f.opens.Load()+f.reads.Load()+f.starts.Load()+f.captures.Load() != 0 {
		t.Fatal("discovery or rejected admission started a session")
	}
	f.listenErr, f.closeErr = errors.New("listener failed"), errors.New("teardown failed")
	s, created, err := f.platform.start(ctx, opts)
	var cleanup *desktop.CleanupError
	if s != nil || created.Control.Token != "" || !errors.Is(err, f.listenErr) || !errors.As(err, &cleanup) || !errors.Is(cleanup, f.closeErr) || !errors.Is(err, desktop.ErrOutcomeUnknown) || f.closes.Load() != 1 {
		t.Fatalf("partial startup did not roll back: %+v %v", created, err)
	}
}

func TestStrictHostStartupRollback(t *testing.T) {
	for _, phase := range []string{"binding", "activation"} {
		t.Run(phase, func(t *testing.T) {
			f := newHostFixture()
			opts := f.options(t, v1.DesktopPolicyShared)
			f.closeErr = errors.New("cleanup failed")
			f.platform.inspect = func(ctx context.Context, n strictNeeds) (strictStatus, error) {
				if phase == "binding" || f.listening.Load() {
					return strictStatus{}, ErrDesktopCapturePermissionRequired
				}
				return f.inspect(ctx, n)
			}
			s, created, err := f.platform.start(t.Context(), opts)
			var cleanup *desktop.CleanupError
			if s != nil || created.Control.Token != "" || !errors.Is(err, ErrDesktopCapturePermissionRequired) || !errors.Is(err, desktop.ErrOutcomeUnknown) || !errors.As(err, &cleanup) || !errors.Is(cleanup.Err, f.closeErr) {
				t.Fatalf("failed to retain startup and cleanup errors: %v", err)
			}
			if (f.starts.Load() == 1) != (phase == "activation") || f.closes.Load() != 1 || f.listening.Load() || f.injections.Load() != 0 {
				t.Fatal("invalid startup or rollback lifecycle")
			}
		})
	}
}

func TestStrictHostReadOnlyScope(t *testing.T) {
	f := newHostFixture()
	opts := f.options(t, v1.DesktopPolicyReadOnly)
	opts.Request.Require.Observations = []string{v1.DesktopObservationScreenshot}
	opts.Lease, opts.Gate = new(control.Lease), make(chan struct{})
	s, created := f.start(t, opts)
	ctx := t.Context()
	if _, err := s.Snapshot(ctx, "", v1.DesktopElementQuery{}); !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Fatalf("unexpected windows: %v", err)
	}
	if _, err := s.Screenshot(ctx, "", v1.DesktopScreenshotOptions{DisplayID: "display-1"}); err == nil || f.captures.Load() != 0 {
		t.Fatal("alternate display was captured")
	}
	frame, err := s.Screenshot(ctx, "", v1.DesktopScreenshotOptions{})
	if err != nil || frame.ValidateFor(created) != nil || frame.DisplayWidth != 320 || frame.DisplayHeight != 200 || frame.ScaleFactor != 2 || created.Displays[0].Y != -33 {
		t.Fatalf("mapping lost: %d x %d, %v", frame.Width, frame.Height, err)
	}
	if err := s.PhysicalTakeover(ctx); !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("physical upgrade: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for _, n := range f.needs[1:] {
		if n != (strictNeeds{screenshot: true}) {
			t.Fatalf("unrequested preflight %+v", n)
		}
	}
	if f.reads.Load()+f.trees.Load()+f.starts.Load()+f.injections.Load()+f.releases.Load() != 0 || created.ControlEpoch != 0 {
		t.Fatal("read-only session used native input or queried unrelated data")
	}
}

func TestStrictHostVirtualCoordinates(t *testing.T) {
	d := v1.DesktopDisplay{ID: strictDisplayPrefix + "fixture", X: -320, Y: -33, Width: 320, Height: 200}
	for _, tc := range []struct {
		vx, span, x int
		valid       bool
	}{
		{-320, 2240, 0, true},
		{-320, 2240, 319, true},
		{0, 1920, 0, false},
		{-320, 0, 0, false},
		{-320, 131072, 1, false},
	} {
		_, _, x, y, err := mapDesktopPointToVirtualDesktop(float64(tc.x), 0, "frame", d.Width, d.Height, d, tc.vx, d.Y, tc.span, d.Height)
		if tc.valid && (err != nil || x != tc.x+d.X || y != d.Y) || !tc.valid && !errors.Is(err, errDesktopDisplayChanged) {
			t.Fatalf("virtual desktop %+v resolved to %d,%d: %v", tc, x, y, err)
		}
	}
}

func TestStrictHostTargetBounds(t *testing.T) {
	f := newHostFixture()
	opts := f.options(t, v1.DesktopPolicyTargeted)
	a := f.platform.prepare(t.Context(), &opts, f.status.displays[1])
	defer func() {
		if err := a.Close(); err != nil {
			t.Error(err)
		}
	}()
	w := f.items[1]
	for _, x := range []int{-321, -320, -25, -15} {
		n := v1.DesktopUIElement{WindowID: w.ID, Enabled: true, Actions: []string{"invoke"}, Ref: "e1", Bounds: v1.DesktopRect{X: x, Y: 0, Width: 10, Height: 10}}
		tree, err := a.indexTree(w, []DesktopResolvedElement{{Element: n}})
		if err != nil || len(tree) != 1 || (len(tree[0].Actions) > 0) != (x == -320) {
			t.Fatalf("unproven display or window bounds accepted at %d: %+v %v", x, tree, err)
		}
	}
}

func fixtureTreeAction(t *testing.T, s *desktop.Session, state v1.DesktopSession) v1.DesktopStrictAction {
	t.Helper()
	ctx, token := t.Context(), state.Control.Token
	list, err := s.Snapshot(ctx, token, v1.DesktopElementQuery{})
	if err != nil || len(list.Windows) != 1 || list.Windows[0].ID != "window-2" || list.ActiveWindow == nil || len(list.Displays) != 1 {
		t.Fatalf("foreign display in snapshot: %+v, %v", list, err)
	}
	q := v1.DesktopElementQuery{IncludeTree: true, WindowID: list.Windows[0].ID}
	tree, err := s.Snapshot(ctx, token, q)
	if err != nil || len(tree.Elements) != 2 || tree.Accessibility.BackgroundDispatch {
		t.Fatalf("tree: %+v, %v", tree, err)
	}
	e := tree.Elements[0]
	if e.FrameBounds == nil || e.FrameBounds.X != 11 || e.FrameBounds.Y != 10 || !slices.Equal(e.Actions, []string{"set_value"}) || tree.Elements[1].Value != "" || len(tree.Elements[1].Actions) != 0 {
		t.Fatalf("wrong frame bounds or capabilities: %+v", tree.Elements)
	}
	return v1.DesktopStrictAction{
		Kind: "set_value", Text: new(""), Mode: "accessibility", Ref: e.Ref, WindowID: e.WindowID,
		ObservationID: tree.ObservationID, ControlToken: token, ExpectedEpoch: state.ControlEpoch,
	}
}

func TestStrictHostExactTree(t *testing.T) {
	ctx := t.Context()
	f := newHostFixture()
	opts := f.options(t, v1.DesktopPolicyTargeted)
	opts.Request.Require.Actions = []v1.DesktopActionSpec{{Kind: "set_value", Mode: "accessibility"}}
	opts.Request.Require.Observations = []string{v1.DesktopObservationWindows, v1.DesktopObservationTree}
	s, state := f.start(t, opts)
	token := state.Control.Token
	for _, id := range []string{"", "window-1", "window-2"} {
		if _, err := s.Snapshot(ctx, token, v1.DesktopElementQuery{WindowID: id, IncludeTree: true}); err == nil || f.trees.Load() != 0 {
			t.Fatal("tree without list or explicit target")
		}
	}
	previous := fixtureTreeAction(t, s, state)
	for _, fault := range []string{"previous_ref", "other_window", "mode", "native_id", "readonly", "new_pid"} {
		a := fixtureTreeAction(t, s, state)
		switch fault {
		case "previous_ref":
			a.Ref = previous.Ref
		case "other_window":
			a.WindowID = "window-1"
		case "mode":
			a.Mode = "auto"
		case "native_id":
			f.engine.stale.Store(true)
		case "readonly":
			f.engine.readonly.Store(true)
		case "new_pid":
			f.state.Lock()
			f.items[1].PID++
			f.state.Unlock()
		}
		_, err := s.Action(ctx, a)
		if !errors.Is(err, desktop.ErrNotDelivered) || fault != "mode" && !errors.Is(err, v1.ErrElementStale) {
			t.Fatalf("%s: %v", fault, err)
		}
		f.engine.stale.Store(false)
		f.engine.readonly.Store(false)
	}
	if f.starts.Load()+f.injections.Load()+f.sends.Load()+f.captures.Load() != 0 {
		t.Fatal("targeted failure invoked a fallback")
	}
}

func TestStrictHostRejectsForeignTree(t *testing.T) {
	f := newHostFixture()
	s, state := f.start(t, f.options(t, v1.DesktopPolicyReadOnly))
	ctx, token := t.Context(), state.Control.Token
	if _, err := s.Snapshot(ctx, token, v1.DesktopElementQuery{}); err != nil {
		t.Fatal(err)
	}
	f.engine.foreign.Store(true)
	_, err := s.Snapshot(ctx, token, v1.DesktopElementQuery{IncludeTree: true, WindowID: "window-2"})
	if !errors.Is(err, v1.ErrElementStale) || f.captures.Load()+f.starts.Load() != 0 {
		t.Fatalf("foreign control: %v", err)
	}
}

func fixtureFrameAction(t *testing.T, s *desktop.Session, state v1.DesktopSession) v1.DesktopStrictAction {
	t.Helper()
	shot, err := s.Screenshot(t.Context(), state.Control.Token, v1.DesktopScreenshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return v1.DesktopStrictAction{Kind: "type", Text: new("12345678abcdefgh"), ControlToken: state.Control.Token, ExpectedEpoch: state.ControlEpoch, ObservationID: shot.ObservationID}
}

func TestStrictHostBatchFailures(t *testing.T) {
	for _, tc := range []struct {
		name     string
		change   func(*hostFixture)
		terminal bool
	}{
		{"windows_dpi", func(f *hostFixture) { f.status.displays[1].DPI = 120 }, true},
		{"retina_scale", func(f *hostFixture) { f.status.displays[1].ScaleFactor = 1 }, true},
		{"origin", func(f *hostFixture) { f.status.displays[1].X++ }, true},
		{"unplug", func(f *hostFixture) { f.status.displays = f.status.displays[:1] }, true},
		{"login", func(f *hostFixture) { f.status.instance = "replacement" }, true},
		{"permission", func(f *hostFixture) { f.fault = ErrDesktopCapturePermissionRequired }, true},
		{"listener", func(f *hostFixture) { f.listening.Store(false) }, true},
		{"policy", func(f *hostFixture) { f.denied.Store(true) }, true},
		{"lock", func(f *hostFixture) { f.fault = ErrDesktopLocked }, false},
		{"focus", func(f *hostFixture) { f.focus = "replacement" }, false},
		{"eligibility", func(f *hostFixture) { f.blocked = true }, false},
		{"other_display", func(f *hostFixture) { f.items[1].DisplayID = "display-1"; f.items[1].Bounds.X = 0 }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHostFixture()
			f.after = func(context.Context) {
				f.state.Lock()
				defer f.state.Unlock()
				tc.change(f)
			}
			s, created := f.start(t, f.options(t, v1.DesktopPolicyShared))
			a := fixtureFrameAction(t, s, created)
			if _, err := s.Action(t.Context(), a); !errors.Is(err, desktop.ErrOutcomeUnknown) || errors.Is(err, desktop.ErrNotDelivered) {
				t.Fatalf("partial batch: %v", err)
			}
			if f.injections.Load() != 1 || f.releases.Load() < 1 || s.Current(a.ObservationID) || s.Info().DisplayID != "display-2" {
				t.Fatal("continued, retained or rerouted a stale action")
			}
			if tc.terminal != (s.Cause() != nil) {
				t.Fatalf("terminal=%t, cause=%v", tc.terminal, s.Cause())
			}
			if tc.name == "lock" {
				if !s.Info().DesktopLocked {
					t.Fatal("lock not published")
				}
				f.state.Lock()
				f.fault = nil
				f.state.Unlock()
				if err := s.Check(t.Context()); err != nil || !s.Info().ObservationNeeded || s.Info().DesktopLocked {
					t.Fatalf("unlock restored old authority: %v", err)
				}
			}
		})
	}
}

func TestStrictHostPhysicalTakeover(t *testing.T) {
	f := newHostFixture()
	started := make(chan struct{})
	f.after = func(ctx context.Context) {
		close(started)
		<-ctx.Done()
	}
	s, state := f.start(t, f.options(t, v1.DesktopPolicyShared))
	a := fixtureFrameAction(t, s, state)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := s.Action(ctx, a)
		result <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := f.host.SetControlOwner("manual"); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, desktop.ErrOutcomeUnknown) || f.injections.Load() != 1 || f.releases.Load() != 1 {
		t.Fatalf("failed to drain: %v", err)
	}
	if info := s.Info(); info.ControlOwner != "manual" || info.ControlEpoch != 2 || !info.ObservationNeeded || s.Current(a.ObservationID) {
		t.Fatalf("invalid local takeover: %+v", info)
	}
	if _, err := s.Screenshot(ctx, a.ControlToken, v1.DesktopScreenshotOptions{}); !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("old token survived local takeover: %v", err)
	}
	if err := f.host.SetControlOwner("agent"); !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("legacy handback: %v", err)
	}
	if grant, err := s.Control(ctx, v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 2}, true); err != nil || grant.Token == "" || grant.ControlEpoch != 3 {
		t.Fatalf("manual reclaim: %v", err)
	}
}

func TestStrictHostClickReplacement(t *testing.T) {
	f := newHostFixture()
	hits := []string{"editor", "popup"}
	f.hit = func() string {
		id := hits[0]
		hits = hits[1:]
		return id
	}
	s, state := f.start(t, f.options(t, v1.DesktopPolicyShared))
	a := fixtureFrameAction(t, s, state)
	a.Kind, a.Text, a.Button, a.CoordSpace, a.X, a.Y = "click", nil, "left", "frame", new(0), new(0)
	_, err := s.Action(t.Context(), a)
	if !errors.Is(err, desktop.ErrNotDelivered) || !errors.Is(err, control.ErrStaleObservation) || len(hits) != 0 || f.injections.Load() != 0 {
		t.Fatalf("changed hit was not rejected before dispatch: %v", err)
	}
}

func TestStrictHostRejectsAdjacentOccluder(t *testing.T) {
	for _, phase := range []string{"on_frame", "after_frame"} {
		t.Run(phase, func(t *testing.T) {
			f := newHostFixture()
			// The centre belongs to display-1, but this window covers the click
			// on display-2. A hit-test can look through a disabled window.
			overlap := v1.DesktopRect{X: -321, Y: -33, Width: 800, Height: 90}
			if phase == "on_frame" {
				f.items[0].Bounds = overlap
			}
			s, state := f.start(t, f.options(t, v1.DesktopPolicyShared))
			a := fixtureFrameAction(t, s, state)
			f.state.Lock()
			f.items[0].Bounds = overlap
			f.state.Unlock()
			if phase == "after_frame" {
				if err := s.CheckObservation(t.Context(), a.ObservationID); !errors.Is(err, control.ErrStaleObservation) || s.Current(a.ObservationID) {
					t.Errorf("new overlay did not retire the old frame: %v", err)
				}
			}
			a.Kind, a.Text, a.Button, a.CoordSpace, a.X, a.Y = "click", nil, "left", "frame", new(0), new(0)
			if _, err := s.Action(t.Context(), a); !errors.Is(err, desktop.ErrNotDelivered) || f.injections.Load() != 0 {
				t.Fatalf("clicked behind a window: %v", err)
			}
		})
	}
}

func TestStrictHostRevalidatesAtPublication(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*hostFixture)
		want   error
	}{
		{"replaced_window", func(f *hostFixture) { f.items[1].ID = "replacement" }, v1.ErrElementStale},
		{"reused_pid_and_id", func(f *hostFixture) { f.started++ }, v1.ErrElementStale},
		{"lost_process", func(f *hostFixture) { f.started = 0 }, v1.ErrElementStale},
		{"revoked", func(f *hostFixture) { f.status.tree = false }, desktop.ErrEvidenceLost},
		{"locked", func(f *hostFixture) { f.fault = ErrDesktopLocked }, desktop.ErrLocked},
		{"ambiguous_display", func(f *hostFixture) { f.status.displays = append(f.status.displays, f.status.displays[1]) }, desktop.ErrEvidenceLost},
		{"ambiguous_window", func(f *hostFixture) { f.items[0].ID = f.items[1].ID }, v1.ErrElementStale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHostFixture()
			opts := f.options(t, v1.DesktopPolicyTargeted)
			opts.Request.Require.Actions = []v1.DesktopActionSpec{{Kind: "set_value", Mode: "accessibility"}}
			s, state := f.start(t, opts)
			a := fixtureTreeAction(t, s, state)
			if err := s.CheckObservation(t.Context(), a.ObservationID); err != nil {
				t.Fatal(err)
			}
			f.state.Lock()
			tc.change(f)
			f.state.Unlock()
			if err := s.CheckObservation(t.Context(), a.ObservationID); !errors.Is(err, tc.want) || s.Current(a.ObservationID) {
				t.Errorf("stale tree remained publishable: %v", err)
			}
			if _, err := s.Action(t.Context(), a); !errors.Is(err, desktop.ErrNotDelivered) || f.sends.Load()+f.injections.Load()+f.captures.Load() != 0 {
				t.Fatalf("stale target fallback: %v", err)
			}
		})
	}
}

func TestStrictHostRevocationDuringLastTargetCheck(t *testing.T) {
	for _, loss := range []string{"listener", "lock", "permission", "geometry"} {
		t.Run(loss, func(t *testing.T) {
			f := newHostFixture()
			f.onCheck = func(_ context.Context, check int32) {
				if check != 2 {
					return
				}
				f.state.Lock()
				defer f.state.Unlock()
				switch loss {
				case "listener":
					f.listening.Store(false)
				case "lock":
					f.fault = ErrDesktopLocked
				case "permission":
					f.status.shared = false
				case "geometry":
					f.status.displays[1].X++
				}
			}
			s, state := f.start(t, f.options(t, v1.DesktopPolicyShared))
			a := fixtureFrameAction(t, s, state)
			_, err := s.Action(t.Context(), a)
			if !errors.Is(err, desktop.ErrNotDelivered) || errors.Is(err, desktop.ErrOutcomeUnknown) || f.injections.Load() != 0 {
				t.Fatalf("native state changed while resolving focus, injections=%d, err=%v", f.injections.Load(), err)
			}
			if loss == "lock" && !s.Info().DesktopLocked || loss != "lock" && !errors.Is(s.Cause(), desktop.ErrEvidenceLost) {
				t.Fatalf("loss not recorded: %v", s.Cause())
			}
		})
	}
}

func TestStrictHostSharedTargetReplacement(t *testing.T) {
	for _, change := range []string{"pid_reused", "unknown_start", "window_during_focus", "popup_during_focus"} {
		t.Run(change, func(t *testing.T) {
			f := newHostFixture()
			f.onCheck = func(_ context.Context, check int32) {
				if check != 2 {
					return
				}
				f.state.Lock()
				defer f.state.Unlock()
				switch change {
				case "window_during_focus":
					f.items[1].ID = "new-owner"
				case "popup_during_focus":
					f.items[0], f.items[1].Active = f.items[1], false
					f.items[0].ID = "popup"
				}
			}
			opts := f.options(t, v1.DesktopPolicyShared)
			opts.Request.Require.Observations = []string{v1.DesktopObservationScreenshot}
			s, state := f.start(t, opts)
			a := fixtureFrameAction(t, s, state)
			f.state.Lock()
			switch change {
			case "pid_reused":
				f.started++
			case "unknown_start":
				f.started = 0
			}
			f.state.Unlock()
			if _, err := s.Action(t.Context(), a); !errors.Is(err, desktop.ErrNotDelivered) || f.injections.Load() != 0 {
				t.Fatalf("unproven target received %d batches, err=%v", f.injections.Load(), err)
			}
		})
	}
}

func TestStrictHostSharedRestrictions(t *testing.T) {
	f := newHostFixture()
	s, state := f.start(t, f.options(t, v1.DesktopPolicyShared))
	for _, text := range []string{"", "before\tafter", "line\nbreak"} {
		a := fixtureFrameAction(t, s, state)
		a.Text = &text
		if _, err := s.Action(t.Context(), a); !errors.Is(err, desktop.ErrNotDelivered) || !errors.Is(err, v1.ErrCapabilityUnavailable) {
			t.Fatalf("unexpected delivery for %q: %v", text, err)
		}
	}
	a := fixtureFrameAction(t, s, state)
	a.Kind, a.Text, a.Key = "key", nil, "f12"
	if _, err := s.Action(t.Context(), a); !errors.Is(err, desktop.ErrNotDelivered) || f.injections.Load() != 0 {
		t.Fatalf("unnegotiated input: %v", err)
	}
}

func TestStrictHostInFlightFrame(t *testing.T) {
	for _, cause := range []string{"scale", "canceled", "listener"} {
		t.Run(cause, func(t *testing.T) {
			f := newHostFixture()
			f.observeStarted, f.observeContinue = make(chan struct{}), make(chan struct{})
			s, state := f.start(t, f.options(t, v1.DesktopPolicyShared))
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			result := make(chan error, 1)
			go func() {
				shot, err := s.Screenshot(ctx, state.Control.Token, v1.DesktopScreenshotOptions{})
				if shot.ObservationID != "" || len(shot.PNG) > 0 {
					t.Error("stale pixels escaped")
				}
				result <- err
			}()
			select {
			case <-f.observeStarted:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			want := desktop.ErrEvidenceLost
			switch cause {
			case "canceled":
				want = context.Canceled
				cancel()
			case "scale":
				f.state.Lock()
				f.status.displays[1].ScaleFactor = 1.5
				f.state.Unlock()
			case "listener":
				f.listening.Store(false)
			}
			close(f.observeContinue)
			if err := <-result; !errors.Is(err, want) || !s.Info().ObservationNeeded {
				t.Fatalf("stale capture: %v", err)
			}
		})
	}
}

func TestStrictHostReleaseFailure(t *testing.T) {
	f := newHostFixture()
	f.stopErr = errors.New("release failed")
	s, state, err := f.platform.start(t.Context(), f.options(t, v1.DesktopPolicyShared))
	if err != nil {
		t.Fatal(err)
	}
	grant, err := s.Control(t.Context(), v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: state.ControlEpoch}, true)
	if grant.Token != "" || !errors.Is(err, control.ErrFrozen) || !errors.Is(err, f.stopErr) {
		t.Fatalf("release failure: %v", err)
	}
	if err := s.Close(); !errors.Is(err, f.stopErr) || f.closes.Load() != 1 || f.listening.Load() {
		t.Fatalf("cleanup: %v", err)
	}
}
