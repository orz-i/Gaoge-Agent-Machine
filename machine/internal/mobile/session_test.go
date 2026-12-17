package mobile_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/lifecycle"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/mobile"
)

const testMachineID = "android-0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

type fakeDriver struct {
	mu           sync.Mutex
	binding      mobile.Binding
	bindingErr   error
	bindingFn    func(context.Context, mobile.Target) (mobile.Binding, error)
	screenshotFn func(context.Context) (v1.MobileScreenshotResult, error)
	snapshotFn   func(context.Context, v1.DesktopElementQuery) (v1.MobileSnapshot, error)
	executeFn    func(context.Context, v1.MobileStrictAction, mobile.Dispatch) (mobile.Receipt, error)
	stopFn       func(context.Context) error
	closeErr     error
	stopCalls    int
	closeCalls   int
	lastAction   v1.MobileStrictAction
	done         chan struct{}
	closeOnce    sync.Once
}

func newFakeDriver(profile v1.MobileProfile) *fakeDriver {
	return &fakeDriver{
		binding: mobile.Binding{
			MachineID:     testMachineID,
			Instance:      "inst-1",
			View:          "view-1",
			ActivePackage: "com.example.app",
			Bound:         profile,
			Display:       portraitDisplay(),
		},
		done: make(chan struct{}),
	}
}

func (d *fakeDriver) Binding(ctx context.Context, target mobile.Target) (mobile.Binding, error) {
	d.mu.Lock()
	fn := d.bindingFn
	b := d.binding
	err := d.bindingErr
	d.mu.Unlock()
	if fn != nil {
		return fn(ctx, target)
	}
	return b, err
}

func (d *fakeDriver) Screenshot(ctx context.Context) (v1.MobileScreenshotResult, error) {
	d.mu.Lock()
	fn := d.screenshotFn
	disp := d.binding.Display
	d.mu.Unlock()
	if fn != nil {
		return fn(ctx)
	}
	return v1.MobileScreenshotResult{
		PNG:         []byte{0x89, 'P', 'N', 'G'},
		DisplayID:   disp.ID,
		Width:       disp.Width,
		Height:      disp.Height,
		Rotation:    disp.Rotation,
		DPI:         disp.DPI,
		ScaleFactor: disp.ScaleFactor,
	}, nil
}

func (d *fakeDriver) Snapshot(ctx context.Context, query v1.DesktopElementQuery) (v1.MobileSnapshot, error) {
	d.mu.Lock()
	fn := d.snapshotFn
	disp := d.binding.Display
	d.mu.Unlock()
	if fn != nil {
		return fn(ctx, query)
	}
	return v1.MobileSnapshot{
		DisplayID: disp.ID,
		Displays:  []v1.MobileDisplay{disp},
		Width:     disp.Width,
		Height:    disp.Height,
		Rotation:  disp.Rotation,
		Windows:   []v1.MobileWindow{{ID: "10", Title: "Main", PackageName: "com.example.app", DisplayID: disp.ID, Active: true}},
	}, nil
}

func (d *fakeDriver) Execute(ctx context.Context, action v1.MobileStrictAction, dispatch mobile.Dispatch) (mobile.Receipt, error) {
	d.mu.Lock()
	d.lastAction = action
	fn := d.executeFn
	d.mu.Unlock()
	if fn != nil {
		return fn(ctx, action, dispatch)
	}
	if err := dispatch(func() error { return nil }); err != nil {
		return mobile.Receipt{}, err
	}
	return mobile.Receipt{ActivePackage: "com.example.app"}, nil
}

func (d *fakeDriver) Stop(ctx context.Context) error {
	d.mu.Lock()
	d.stopCalls++
	fn := d.stopFn
	d.mu.Unlock()
	if fn != nil {
		return fn(ctx)
	}
	return nil
}

func (d *fakeDriver) Done() <-chan struct{} { return d.done }

func (d *fakeDriver) Close() error {
	d.mu.Lock()
	d.closeCalls++
	err := d.closeErr
	d.mu.Unlock()
	d.closeOnce.Do(func() { close(d.done) })
	return err
}

func (d *fakeDriver) setDisplay(disp v1.MobileDisplay, view string) {
	d.mu.Lock()
	d.binding.Display = disp
	if view != "" {
		d.binding.View = view
	}
	d.mu.Unlock()
}

func (d *fakeDriver) setLocked(locked bool) {
	d.mu.Lock()
	d.binding.Locked = locked
	d.mu.Unlock()
}

func portraitDisplay() v1.MobileDisplay {
	return v1.MobileDisplay{ID: "0", Name: "Built-in Screen", Primary: true, Width: 1080, Height: 2400, Rotation: 0, DPI: 420, ScaleFactor: 2.625}
}

func landscapeDisplay() v1.MobileDisplay {
	return v1.MobileDisplay{ID: "0", Name: "Built-in Screen", Primary: true, Width: 2400, Height: 1080, Rotation: 90, DPI: 420, ScaleFactor: 2.625}
}

func readOnlyProfile() v1.MobileProfile {
	return v1.MobileProfile{
		Target:        v1.MobileTargetInteractive,
		InputPolicy:   v1.MobilePolicyReadOnly,
		PrivilegeTier: v1.MobilePrivilegeADBShell,
		Observations:  []string{v1.MobileObservationScreenshot, v1.MobileObservationWindows, v1.MobileObservationTree},
		Actions:       []v1.MobileActionSpec{},
	}
}

func targetedProfile() v1.MobileProfile {
	return v1.MobileProfile{
		Target:          v1.MobileTargetInteractive,
		InputPolicy:     v1.MobilePolicyTargeted,
		PrivilegeTier:   v1.MobilePrivilegeADBShell,
		AllowedPackages: []string{"com.example.app"},
		Observations:    []string{v1.MobileObservationScreenshot, v1.MobileObservationWindows, v1.MobileObservationTree},
		Actions: []v1.MobileActionSpec{
			{Kind: "invoke", Mode: "accessibility"},
			{Kind: "set_value", Mode: "accessibility"},
		},
	}
}

func sharedProfile() v1.MobileProfile {
	return v1.MobileProfile{
		Target:          v1.MobileTargetInteractive,
		InputPolicy:     v1.MobilePolicyShared,
		PrivilegeTier:   v1.MobilePrivilegeADBShell,
		AllowedPackages: []string{"com.example.app"},
		Observations:    []string{v1.MobileObservationScreenshot, v1.MobileObservationWindows, v1.MobileObservationTree},
		Actions: []v1.MobileActionSpec{
			{Kind: "tap", CoordSpace: "frame"},
			{Kind: "swipe", CoordSpace: "frame"},
			{Kind: "launch_app"},
		},
	}
}

func managedSharedProfile() v1.MobileProfile {
	profile := sharedProfile()
	profile.Target = v1.MobileTargetManaged
	return profile
}

func sessionOptions(profile v1.MobileProfile) mobile.Options {
	return mobile.Options{
		Info: v1.ComputerSession{
			ID:        "mob-1",
			MachineID: testMachineID,
			Kind:      "mobile",
			ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano),
		},
		Request: v1.MobileStrictCreate{
			DisplayID: "0",
			Require:   profile,
		},
		Discovery: v1.MobileDiscovery{
			Mobiles:      []v1.MobileSession{},
			Capabilities: []v1.MobileProfile{readOnlyProfile(), targetedProfile(), sharedProfile()},
			Displays:     []v1.MobileDisplay{portraitDisplay()},
		},
		Reauthorize: func(context.Context) error { return nil },
	}
}

func managedSessionOptions(profile v1.MobileProfile) mobile.Options {
	opts := sessionOptions(profile)
	opts.Request = v1.MobileStrictCreate{Width: 1080, Height: 2400, Require: profile}
	opts.Discovery.Capabilities = append(opts.Discovery.Capabilities, profile)
	return opts
}

func openSession(t *testing.T, profile v1.MobileProfile) (*mobile.Session, v1.MobileSession, *fakeDriver) {
	t.Helper()
	drv := newFakeDriver(profile)
	sess, created, err := mobile.New(t.Context(), sessionOptions(profile), drv)
	if err != nil {
		t.Fatalf("mobile.New: %v", err)
	}
	t.Cleanup(func() {
		if err := sess.Close(); err != nil && drv.closeErr == nil {
			t.Errorf("close session: %v", err)
		}
	})
	return sess, created, drv
}

func TestSessionReadOnly(t *testing.T) {
	t.Parallel()
	sess, created, _ := openSession(t, readOnlyProfile())
	if created.Control.Mode != v1.MobilePolicyReadOnly || created.Control.Token != "" || created.ControlEpoch != 0 {
		t.Fatalf("unexpected read-only control: %+v", created)
	}
	shot, err := sess.Screenshot(t.Context(), "", v1.DesktopScreenshotOptions{})
	if err != nil {
		t.Fatalf("Screenshot: %v", err)
	}
	if shot.Width != 1080 || shot.Height != 2400 || shot.ObservationID == "" {
		t.Fatalf("unexpected screenshot: %+v", shot)
	}
	if err := sess.CheckObservation(t.Context(), shot.ObservationID); err != nil {
		t.Fatalf("CheckObservation: %v", err)
	}
	if err := sess.CheckObservation(t.Context(), ""); !errors.Is(err, control.ErrStaleObservation) {
		t.Fatalf("empty observation ID should fail: %v", err)
	}
	if _, err := sess.Screenshot(t.Context(), "unexpected-token", v1.DesktopScreenshotOptions{}); !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("read-only with token: got %v", err)
	}
	if _, err := sess.Action(t.Context(), v1.MobileStrictAction{Kind: "launch_app", PackageName: "com.example.app"}); !errors.Is(err, mobile.ErrNotDelivered) || !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("read-only Action: got %v", err)
	}
	if _, err := sess.Control(t.Context(), v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1}, true); !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("read-only Control: got %v", err)
	}
	if err := sess.DisconnectManual(t.Context(), 1, "tok"); !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("read-only DisconnectManual: got %v", err)
	}
}

func TestSessionTargetedRedactionAndRefRemapping(t *testing.T) {
	t.Parallel()
	sess, created, drv := openSession(t, targetedProfile())
	token := created.Control.Token
	if token == "" || sess.Info().Control.Token != "" {
		t.Fatalf("token must be returned on create and hidden on Info")
	}
	drv.snapshotFn = func(context.Context, v1.DesktopElementQuery) (v1.MobileSnapshot, error) {
		disp := portraitDisplay()
		return v1.MobileSnapshot{
			DisplayID: disp.ID,
			Displays:  []v1.MobileDisplay{disp},
			Width:     disp.Width,
			Height:    disp.Height,
			Windows:   []v1.MobileWindow{{ID: "10", Title: "Login", DisplayID: disp.ID, Active: true}},
			Elements: []v1.MobileUIElement{
				{
					DesktopUIElement: v1.DesktopUIElement{
						Ref: "e0", WindowID: "10", Role: "group", Name: "Form", Enabled: true,
					},
				},
				{
					DesktopUIElement: v1.DesktopUIElement{
						Ref: "e1", ParentRef: "e0", WindowID: "10", Role: "textbox",
						Name: "Secret Label", Value: "hunter2", AutomationID: "com.example:id/pw",
						Enabled: true, Password: true, Actions: []string{"set_value"},
					},
					ContentDesc: "Secret Desc",
				},
			},
		}, nil
	}
	snap, err := sess.Snapshot(t.Context(), token, v1.DesktopElementQuery{IncludeTree: true, WindowID: "10"})
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(snap.Elements) != 2 {
		t.Fatalf("expected 2 elements, got %d", len(snap.Elements))
	}
	rootEl, pwEl := snap.Elements[0], snap.Elements[1]
	if rootEl.Ref == "e0" || pwEl.Ref == "e1" || pwEl.ParentRef != rootEl.Ref {
		t.Fatalf("refs not remapped cleanly: root=%q pw=%q parent=%q", rootEl.Ref, pwEl.Ref, pwEl.ParentRef)
	}
	if pwEl.Value != "" || pwEl.Name != "" || pwEl.ContentDesc != "" {
		t.Fatalf("password fields leaked: %+v", pwEl)
	}
	if pwEl.AutomationID != "com.example:id/pw" {
		t.Fatalf("automationId should remain intact: %q", pwEl.AutomationID)
	}
	if snap.ActivePackage != "com.example.app" || snap.ObservationNeeded {
		t.Fatalf("unexpected snapshot metadata: %+v", snap)
	}

	val := "new-pass"
	_, err = sess.Action(t.Context(), v1.MobileStrictAction{
		Kind: "set_value", Mode: "accessibility", WindowID: "10", Ref: "e1", Text: &val,
		ControlToken: token, ExpectedEpoch: 1, ObservationID: snap.ObservationID,
	})
	if !errors.Is(err, mobile.ErrNotDelivered) || !errors.Is(err, v1.ErrElementStale) {
		t.Fatalf("native ref should be rejected: %v", err)
	}

	drv.executeFn = func(_ context.Context, act v1.MobileStrictAction, dispatch mobile.Dispatch) (mobile.Receipt, error) {
		if err := dispatch(func() error { return nil }); err != nil {
			return mobile.Receipt{}, err
		}
		return mobile.Receipt{EffectReadBack: true, ActivePackage: "com.example.app"}, nil
	}
	res, err := sess.Action(t.Context(), v1.MobileStrictAction{
		Kind: "set_value", Mode: "accessibility", WindowID: "10", Ref: pwEl.Ref, Text: &val,
		ControlToken: token, ExpectedEpoch: 1, ObservationID: snap.ObservationID,
	})
	if err != nil {
		t.Fatalf("Action set_value: %v", err)
	}
	if drv.lastAction.Ref != "e1" || drv.lastAction.ControlToken != "" {
		t.Fatalf("driver received wrong action: %+v", drv.lastAction)
	}
	if !res.OK || res.Method != "accessibility" || res.Delivery != v1.DesktopDeliveryVerified || !res.ObservationNeeded || res.Retry == nil || *res.Retry {
		t.Fatalf("unexpected action result: %+v", res)
	}

	// Reusing consumed observation must fail.
	_, err = sess.Action(t.Context(), v1.MobileStrictAction{
		Kind: "set_value", Mode: "accessibility", WindowID: "10", Ref: pwEl.Ref, Text: &val,
		ControlToken: token, ExpectedEpoch: 1, ObservationID: snap.ObservationID,
	})
	if !errors.Is(err, mobile.ErrNotDelivered) {
		t.Fatalf("reused observation should fail: %v", err)
	}
}

func TestSessionRotationLockAndSecure(t *testing.T) {
	t.Parallel()
	sess, created, drv := openSession(t, sharedProfile())
	token := created.Control.Token

	shot1, err := sess.Screenshot(t.Context(), token, v1.DesktopScreenshotOptions{})
	if err != nil {
		t.Fatalf("initial screenshot: %v", err)
	}

	// Rotate to landscape 2400x1080.
	drv.setDisplay(landscapeDisplay(), "view-land")
	_, err = sess.Action(t.Context(), v1.MobileStrictAction{
		Kind: "tap", CoordSpace: "frame", X: new(500), Y: new(2000),
		ControlToken: token, ExpectedEpoch: 1, ObservationID: shot1.ObservationID,
	})
	if !errors.Is(err, mobile.ErrNotDelivered) || !errors.Is(err, mobile.ErrOrientationChanged) {
		t.Fatalf("action after rotation: got %v", err)
	}
	info := sess.Info()
	if info.Width != 2400 || info.Height != 1080 || info.Rotation != 90 {
		t.Fatalf("session geometry not updated: %+v", info)
	}

	// Re-observe directly after another rotation (back to portrait) without prior Action.
	drv.setDisplay(portraitDisplay(), "view-port")
	shot2, err := sess.Screenshot(t.Context(), token, v1.DesktopScreenshotOptions{})
	if err != nil {
		t.Fatalf("re-observe after rotation: %v", err)
	}
	if shot2.Width != 1080 || shot2.Height != 2400 || shot2.Rotation != 0 {
		t.Fatalf("unexpected rotated screenshot: %+v", shot2)
	}
	if _, err := sess.Action(t.Context(), v1.MobileStrictAction{
		Kind: "tap", CoordSpace: "frame", X: new(500), Y: new(2000),
		ControlToken: token, ExpectedEpoch: 1, ObservationID: shot2.ObservationID,
	}); err != nil {
		t.Fatalf("tap on portrait after re-observe: %v", err)
	}

	// FLAG_SECURE keeps session alive.
	drv.mu.Lock()
	drv.screenshotFn = func(context.Context) (v1.MobileScreenshotResult, error) {
		return v1.MobileScreenshotResult{}, mobile.ErrSecureWindowBlocked
	}
	drv.mu.Unlock()
	if _, err := sess.Screenshot(t.Context(), token, v1.DesktopScreenshotOptions{}); !errors.Is(err, mobile.ErrSecureWindowBlocked) {
		t.Fatalf("expected secure window error, got %v", err)
	}
	select {
	case <-sess.Done():
		t.Fatal("session closed on FLAG_SECURE")
	default:
	}
	drv.mu.Lock()
	drv.screenshotFn = nil
	drv.mu.Unlock()

	// Lock / unlock keeps session alive.
	drv.setLocked(true)
	if _, err := sess.Screenshot(t.Context(), token, v1.DesktopScreenshotOptions{}); !errors.Is(err, mobile.ErrLocked) {
		t.Fatalf("expected locked error, got %v", err)
	}
	if !sess.Info().Locked {
		t.Fatal("Info().Locked should be true")
	}
	drv.setLocked(false)
	if _, err := sess.Screenshot(t.Context(), token, v1.DesktopScreenshotOptions{}); err != nil {
		t.Fatalf("screenshot after unlock: %v", err)
	}

	// Changing DisplayID terminates session.
	other := portraitDisplay()
	other.ID = "2"
	drv.setDisplay(other, "view-other")
	if err := sess.Check(t.Context()); !errors.Is(err, mobile.ErrEvidenceLost) {
		t.Fatalf("expected ErrEvidenceLost on displayId change, got %v", err)
	}
	select {
	case <-sess.Done():
	case <-time.After(time.Second):
		t.Fatal("session did not cancel after displayId change")
	}
}

func TestSessionControlTransferAndDisconnect(t *testing.T) {
	t.Parallel()
	sess, created, drv := openSession(t, sharedProfile())
	if _, err := sess.Control(t.Context(), v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1}, false); !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("unauthorized control: got %v", err)
	}
	// Rotate right before handoff; should not freeze session.
	drv.setDisplay(landscapeDisplay(), "view-land")
	manual, err := sess.Control(t.Context(), v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1}, true)
	if err != nil {
		t.Fatalf("Control to manual: %v", err)
	}
	if manual.ControlOwner != "manual" || manual.ControlEpoch != 2 || manual.Token == "" || !manual.ObservationNeeded {
		t.Fatalf("unexpected manual grant: %+v", manual)
	}
	if drv.stopCalls == 0 {
		t.Fatal("expected driver.Stop during transfer")
	}
	if _, err := sess.Screenshot(t.Context(), created.Control.Token, v1.DesktopScreenshotOptions{}); !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("old agent token should be rejected: %v", err)
	}
	if err := sess.DisconnectManual(t.Context(), manual.ControlEpoch, manual.Token); err != nil {
		t.Fatalf("DisconnectManual: %v", err)
	}
	if _, err := sess.Screenshot(t.Context(), manual.Token, v1.DesktopScreenshotOptions{}); !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("disconnected manual token should be rejected: %v", err)
	}
}

func TestSessionDeliveryBoundariesAndCleanup(t *testing.T) {
	t.Parallel()
	sess, created, drv := openSession(t, sharedProfile())
	token := created.Control.Token

	observe := func() string {
		t.Helper()
		shot, err := sess.Screenshot(t.Context(), token, v1.DesktopScreenshotOptions{})
		if err != nil {
			t.Fatalf("Screenshot: %v", err)
		}
		return shot.ObservationID
	}

	// Wrong token must not consume observation.
	obs := observe()
	if _, err := sess.Action(t.Context(), v1.MobileStrictAction{
		Kind: "tap", CoordSpace: "frame", X: new(10), Y: new(10),
		ControlToken: "wrong", ExpectedEpoch: 1, ObservationID: obs,
	}); !errors.Is(err, control.ErrControlDenied) || !errors.Is(err, mobile.ErrNotDelivered) {
		t.Fatalf("wrong token: got %v", err)
	}
	if err := sess.CheckObservation(t.Context(), obs); err != nil {
		t.Fatalf("wrong token should not consume observation: %v", err)
	}

	// Error before dispatch -> ErrNotDelivered, no Stop.
	stopsBefore := drv.stopCalls
	drv.mu.Lock()
	drv.executeFn = func(context.Context, v1.MobileStrictAction, mobile.Dispatch) (mobile.Receipt, error) {
		return mobile.Receipt{}, errors.New("pre-send failure")
	}
	drv.mu.Unlock()
	if _, err := sess.Action(t.Context(), v1.MobileStrictAction{
		Kind: "tap", CoordSpace: "frame", X: new(10), Y: new(10),
		ControlToken: token, ExpectedEpoch: 1, ObservationID: obs,
	}); !errors.Is(err, mobile.ErrNotDelivered) || errors.Is(err, mobile.ErrOutcomeUnknown) {
		t.Fatalf("pre-dispatch error: got %v", err)
	}
	if drv.stopCalls != stopsBefore {
		t.Fatal("pre-dispatch failure should not call Stop")
	}

	// Error after dispatch -> ErrOutcomeUnknown, calls Stop.
	obs = observe()
	drv.mu.Lock()
	drv.executeFn = func(_ context.Context, _ v1.MobileStrictAction, dispatch mobile.Dispatch) (mobile.Receipt, error) {
		if err := dispatch(func() error { return nil }); err != nil {
			return mobile.Receipt{}, err
		}
		return mobile.Receipt{}, errors.New("mid-flight disconnect")
	}
	drv.mu.Unlock()
	if _, err := sess.Action(t.Context(), v1.MobileStrictAction{
		Kind: "tap", CoordSpace: "frame", X: new(10), Y: new(10),
		ControlToken: token, ExpectedEpoch: 1, ObservationID: obs,
	}); !errors.Is(err, mobile.ErrOutcomeUnknown) || errors.Is(err, mobile.ErrNotDelivered) {
		t.Fatalf("post-dispatch error: got %v", err)
	}
	if drv.stopCalls <= stopsBefore {
		t.Fatal("post-dispatch failure should call Stop")
	}

	// Explicit ErrNotDelivered from driver after dispatch stays ErrNotDelivered.
	obs = observe()
	drv.mu.Lock()
	drv.executeFn = func(_ context.Context, _ v1.MobileStrictAction, dispatch mobile.Dispatch) (mobile.Receipt, error) {
		if err := dispatch(func() error { return nil }); err != nil {
			return mobile.Receipt{}, err
		}
		return mobile.Receipt{}, errors.Join(mobile.ErrNotDelivered, v1.ErrElementStale)
	}
	drv.mu.Unlock()
	if _, err := sess.Action(t.Context(), v1.MobileStrictAction{
		Kind: "tap", CoordSpace: "frame", X: new(10), Y: new(10),
		ControlToken: token, ExpectedEpoch: 1, ObservationID: obs,
	}); !errors.Is(err, mobile.ErrNotDelivered) || errors.Is(err, mobile.ErrOutcomeUnknown) {
		t.Fatalf("explicit not-delivered: got %v", err)
	}

	// Close cleanup error wraps into *CleanupError (matching ErrOutcomeUnknown).
	drv.mu.Lock()
	drv.closeErr = errors.New("forward leak")
	drv.mu.Unlock()
	closeErr := sess.Close()
	var cleanupErr *mobile.CleanupError
	if !errors.As(closeErr, &cleanupErr) || !errors.Is(closeErr, mobile.ErrOutcomeUnknown) || !strings.Contains(closeErr.Error(), "forward leak") {
		t.Fatalf("expected CleanupError, got %v", closeErr)
	}
	if !errors.Is(sess.Cause(), lifecycle.ErrClosed) {
		t.Fatalf("expected ErrClosed cause, got %v", sess.Cause())
	}
}

func TestSessionNewClosesDriverOnFailure(t *testing.T) {
	t.Parallel()
	drv := newFakeDriver(readOnlyProfile())
	drv.binding.Locked = true
	drv.closeErr = errors.New("close boom")
	_, _, err := mobile.New(t.Context(), sessionOptions(readOnlyProfile()), drv)
	if !errors.Is(err, mobile.ErrLocked) || !errors.Is(err, mobile.ErrOutcomeUnknown) {
		t.Fatalf("expected ErrLocked + CleanupError, got %v", err)
	}
	if drv.closeCalls != 1 {
		t.Fatalf("expected driver.Close called once, got %d", drv.closeCalls)
	}
}

func TestManagedSessionRequiresIsolationEvidence(t *testing.T) {
	t.Parallel()
	profile := managedSharedProfile()
	opts := managedSessionOptions(profile)
	for _, test := range []struct {
		name      string
		isolation string
		displayID string
	}{
		{name: "isolation", displayID: "5"},
		{name: "display", isolation: "vd-test"},
	} {
		t.Run(test.name, func(t *testing.T) {
			driver := newFakeDriver(profile)
			driver.binding.IsolationID = test.isolation
			driver.binding.Display.ID = test.displayID
			_, _, err := mobile.New(t.Context(), opts, driver)
			if !errors.Is(err, v1.ErrCapabilityUnavailable) || !errors.Is(err, mobile.ErrEvidenceLost) {
				t.Fatalf("managed evidence error = %v", err)
			}
		})
	}
}

func TestManagedSessionClonesSharedChannelsAndRejectsDrift(t *testing.T) {
	t.Parallel()
	profile := managedSharedProfile()
	opts := managedSessionOptions(profile)
	driver := newFakeDriver(profile)
	driver.binding.IsolationID = "vd-test"
	driver.binding.Display.ID = "5"
	driver.binding.SharedChannels = []string{
		v1.MobileSharedChannelAudio,
		v1.MobileSharedChannelClipboard,
		v1.MobileSharedChannelNotifications,
	}
	session, created, err := mobile.New(t.Context(), opts, driver)
	if err != nil {
		t.Fatalf("mobile.New: %v", err)
	}
	t.Cleanup(func() {
		if err := session.Close(); err != nil {
			t.Errorf("session.Close: %v", err)
		}
	})
	want := []string{
		v1.MobileSharedChannelAudio,
		v1.MobileSharedChannelClipboard,
		v1.MobileSharedChannelNotifications,
	}
	if !slices.Equal(created.SharedChannels, want) {
		t.Fatalf("created shared channels = %v, want %v", created.SharedChannels, want)
	}
	created.SharedChannels[0] = "mutated response"
	driver.mu.Lock()
	driver.binding.SharedChannels[1] = "mutated driver"
	driver.mu.Unlock()
	if got := session.Info().SharedChannels; !slices.Equal(got, want) {
		t.Fatalf("shared channels were not cloned: %v", got)
	}

	driver.mu.Lock()
	driver.binding.SharedChannels = []string{v1.MobileSharedChannelAudio}
	driver.mu.Unlock()
	if err := session.Check(t.Context()); !errors.Is(err, mobile.ErrEvidenceLost) {
		t.Fatalf("shared channel drift error = %v", err)
	}
}

func TestSessionClonesSettingsPutValue(t *testing.T) {
	t.Parallel()
	profile := sharedProfile()
	profile.PrivilegeTier = v1.MobilePrivilegeRoot
	profile.Actions = append(profile.Actions, v1.MobileActionSpec{
		Kind: "settings_put", Namespace: v1.MobileSettingsNamespaceSystem,
	})
	opts := sessionOptions(profile)
	opts.Discovery.Capabilities = append(opts.Discovery.Capabilities, profile)
	driver := newFakeDriver(profile)
	session, created, err := mobile.New(t.Context(), opts, driver)
	if err != nil {
		t.Fatalf("mobile.New: %v", err)
	}
	t.Cleanup(func() {
		if err := session.Close(); err != nil {
			t.Errorf("session.Close: %v", err)
		}
	})
	screenshot, err := session.Screenshot(t.Context(), created.Control.Token, v1.DesktopScreenshotOptions{})
	if err != nil {
		t.Fatalf("Screenshot: %v", err)
	}
	value := "0"
	var observedValue *string
	driver.executeFn = func(_ context.Context, action v1.MobileStrictAction, dispatch mobile.Dispatch) (mobile.Receipt, error) {
		observedValue = action.SettingValue
		if err := dispatch(func() error { return nil }); err != nil {
			return mobile.Receipt{}, err
		}
		return mobile.Receipt{}, nil
	}
	_, err = session.Action(t.Context(), v1.MobileStrictAction{
		Kind: "settings_put", Namespace: v1.MobileSettingsNamespaceSystem,
		SettingKey: "screen_brightness", SettingValue: &value,
		ControlToken: created.Control.Token, ExpectedEpoch: 1, ObservationID: screenshot.ObservationID,
	})
	if err != nil {
		t.Fatalf("settings_put Action: %v", err)
	}
	if observedValue == nil || observedValue == &value || *observedValue != "0" {
		t.Fatalf("driver received un-cloned setting value: %v", observedValue)
	}
	value = "changed"
	if *observedValue != "0" {
		t.Fatalf("driver setting value changed with caller input: %q", *observedValue)
	}
}
