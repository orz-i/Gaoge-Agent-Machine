package machine

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func hostTestDisplays() []v1.DesktopDisplay {
	return []v1.DesktopDisplay{
		{ID: "display-1", Primary: true, Width: 2560, Height: 1440},
		{ID: "display-2", X: -2560, Width: 2560, Height: 1440},
	}
}

func TestHostDesktopCoordinateMapping(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		display, x, y, px, py int
		nx, ny                int32
	}{
		{"primary origin", 0, 0, 0, 0, 0, 32774, 22},
		{"negative origin", 1, 0, 0, -2560, 0, 6, 22},
		{"primary center", 0, 640, 360, 1280, 720, 49158, 32790},
		{"negative center", 1, 640, 360, -1280, 720, 16390, 32790},
		{"primary edge", 0, 1280, 720, 2559, 1439, 65529, 65513},
		{"negative edge", 1, 1280, 720, -1, 1439, 32761, 65513},
		{"clamp negative", 1, -500, -40, -2560, 0, 6, 22},
		{"clamp oversized", 0, 9999, 9999, 2559, 1439, 65529, 65513},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nx, ny, px, py := mapFramePointToVirtualDesktop(tc.x, tc.y, 1280, 720, hostTestDisplays()[tc.display], -2560, 0, 5120, 1440)
			if nx != tc.nx || ny != tc.ny || px != tc.px || py != tc.py {
				t.Fatalf("got (%d,%d) pixel (%d,%d), want (%d,%d) pixel (%d,%d)", nx, ny, px, py, tc.nx, tc.ny, tc.px, tc.py)
			}
		})
	}
	if hostNormalizePixel(-5, 0, 1) != 0 || hostNormalizePixel(5, 0, 1) != 65535 {
		t.Fatal("normalization must clamp")
	}
}

func TestHostDesktopHotkeyPolicy(t *testing.T) {
	for _, tc := range []struct {
		keys    []string
		class   string
		blocked bool
	}{
		{[]string{"Ctrl", "Alt", "Del"}, "Application", true},
		{[]string{"Control", "Alt", "End"}, "Application", true},
		{[]string{"Win", "l"}, "Application", true},
		{[]string{"Meta", "L"}, "Application", true},
		{[]string{"Alt", "F4"}, "Progman", true},
		{[]string{"Alt", "F4"}, "WorkerW", true},
		{[]string{"Alt", "F4"}, "Shell_TrayWnd", true},
		{[]string{"Alt", "F4"}, "Application", false},
		{[]string{"Ctrl", "c"}, "Application", false},
		{[]string{"Alt", "Tab"}, "Application", false},
		{[]string{"Win"}, "Application", false},
	} {
		var keys []uint16
		for _, name := range tc.keys {
			key, ok := hostVirtualKey(name)
			if !ok {
				t.Fatalf("missing key mapping %s", name)
			}
			keys = append(keys, key)
		}
		if err := checkHostHotkey(keys, tc.class); errors.Is(err, ErrDesktopHotkeyBlocked) != tc.blocked {
			t.Errorf("%v on %s: %v, blocked=%t", tc.keys, tc.class, err, tc.blocked)
		}
	}
}

type hostTestDriver struct {
	mu              sync.Mutex
	err             error
	block           chan struct{}
	started         chan struct{}
	captures        atomic.Int32
	encodes         atomic.Int32
	injections      atomic.Int32
	releases        atomic.Int32
	version         atomic.Uint64
	observeStarted  chan struct{}
	observeContinue chan struct{}
}

func (*hostTestDriver) displays() ([]v1.DesktopDisplay, error) { return hostTestDisplays(), nil }
func (f *hostTestDriver) windows([]v1.DesktopDisplay) (*v1.DesktopWindow, []v1.DesktopWindow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return &v1.DesktopWindow{ID: "0x123", Title: "Fixture", Active: true}, []v1.DesktopWindow{}, f.err
}

func (f *hostTestDriver) capture(_ v1.DesktopDisplay, _, _ int, _ string, _ int, previous *uint64) (hostDesktopFrame, error) {
	if f.observeStarted != nil {
		close(f.observeStarted)
		<-f.observeContinue
	}
	f.captures.Add(1)
	f.mu.Lock()
	err := f.err
	f.mu.Unlock()
	if err != nil {
		return hostDesktopFrame{}, err
	}
	frame := hostDesktopFrame{width: 1280, height: 720, hash: f.version.Load()}
	if previous == nil || *previous != frame.hash {
		frame.data = []byte("frame")
		f.encodes.Add(1)
	}
	return frame, nil
}

func TestHostDesktopStaleObservationCannotClearHandback(t *testing.T) {
	f := &hostTestDriver{observeStarted: make(chan struct{}), observeContinue: make(chan struct{})}
	d := newHostTestDesktop(t, f)
	result := make(chan error, 1)
	go func() { _, err := d.Screenshot(context.Background()); result <- err }()
	<-f.observeStarted
	for _, owner := range []string{"manual", "agent"} {
		if err := d.SetControlOwner(owner); err != nil {
			t.Fatal(err)
		}
	}
	close(f.observeContinue)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if !d.CachedState().ObservationNeeded {
		t.Fatal("old screenshot cleared a newer handback")
	}
}

func TestHostDesktopQueuedInputFencedAcrossObservedHandback(t *testing.T) {
	f := &hostTestDriver{}
	d := newHostTestDesktop(t, f)
	<-d.gate
	result := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	queued := &hostQueueContext{Context: ctx, entered: make(chan struct{})}
	go func() { _, err := d.ExecuteAction(queued, v1.DesktopAction{Kind: "click"}); result <- err }()
	<-queued.entered
	for _, owner := range []string{"manual", "agent"} {
		if err := d.SetControlOwner(owner); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	d.gate <- struct{}{}
	if err := <-result; !errors.Is(err, ErrObservationRequired) {
		t.Fatalf("queue fence: %v", err)
	}
	if f.injections.Load() != 0 {
		t.Fatal("queued input crossed control epochs")
	}
}

type hostQueueContext struct {
	context.Context
	entered chan struct{}
	once    sync.Once
}

func (c *hostQueueContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.entered) })
	return c.Context.Done()
}

func TestHostDesktopCaptureErrorsAndClose(t *testing.T) {
	f := &hostTestDriver{}
	d := newHostTestDesktop(t, f)
	f.mu.Lock()
	f.err = ErrDesktopLocked
	f.mu.Unlock()
	if _, err := d.Screenshot(context.Background()); !errors.Is(err, ErrDesktopLocked) {
		t.Fatalf("locked screenshot: %v", err)
	}
	if !d.CachedState().DesktopLocked {
		t.Fatal("missing locked state")
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if err := d.SetControlOwner("manual"); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed control: %v", err)
	}
	if _, err := d.Snapshot(context.Background()); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed observation: %v", err)
	}
}

func TestHostDesktopStreamPreservesCapturedDisplayID(t *testing.T) {
	d := newHostTestDesktop(t, &hostTestDriver{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	displays := make(chan string, 10)
	done := make(chan error, 1)
	go func() {
		done <- d.StartDisplayScreencast(ctx, 60, 1280, 720, func(_ []byte, _, _ int, id string) error { displays <- id; return nil })
	}()
	select {
	case id := <-displays:
		if id != "display-1" {
			t.Fatal(id)
		}
	case <-time.After(time.Second):
		t.Fatal("missing initial display frame")
	}
	if _, err := d.ExecuteAction(ctx, v1.DesktopAction{Kind: "select_display", DisplayID: "display-2"}); err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-displays:
		if id != "display-2" {
			t.Fatal(id)
		}
	case <-time.After(time.Second):
		t.Fatal("missing switched display frame")
	}
	cancel()
	<-done
}

func (f *hostTestDriver) execute(ctx context.Context, _ v1.DesktopAction, _ v1.DesktopDisplay, _, _ int, dispatch func(func() error) error) error {
	if f.started != nil {
		close(f.started)
	}
	if f.block != nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-f.block:
		}
	}
	return dispatch(func() error {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.err != nil {
			return f.err
		}
		f.injections.Add(1)
		return nil
	})
}
func (f *hostTestDriver) release() error { f.releases.Add(1); return nil }
func (*hostTestDriver) close() error     { return nil }

func newHostTestDesktop(t *testing.T, f *hostTestDriver) *HostDesktop {
	t.Helper()
	d, err := newHostDesktop(context.Background(), HostDesktopOptions{}, f)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	})
	return d
}

func TestHostDesktopOwnershipObservationAndSafeGestures(t *testing.T) {
	f := &hostTestDriver{}
	d := newHostTestDesktop(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gestures, _ := d.SubscribeEvents(ctx)
	if d.CachedState().ControlEpoch != 1 || d.CachedState().ControlOwner != "agent" {
		t.Fatal("initial ownership")
	}
	for _, owner := range []string{"manual", "agent"} {
		if err := d.SetControlOwner(owner); err != nil {
			t.Fatal(err)
		}
		if owner == "manual" {
			if _, err := d.ExecuteAction(ctx, v1.DesktopAction{Kind: "click"}); !errors.Is(err, ErrManualControl) {
				t.Fatalf("manual: %v", err)
			}
		}
	}
	if _, err := d.ExecuteAction(ctx, v1.DesktopAction{Kind: "click"}); !errors.Is(err, ErrObservationRequired) {
		t.Fatalf("handback: %v", err)
	}
	state, err := d.Snapshot(ctx)
	if err != nil || state.ObservationNeeded || state.ControlEpoch != 3 || state.ObservationID == "" {
		t.Fatalf("snapshot %+v %v", state, err)
	}
	if _, err := d.ExecuteAction(ctx, v1.DesktopAction{Kind: "type", Text: "secret-password"}); err != nil {
		t.Fatal(err)
	}
	for range 9 {
		select {
		case gesture := <-gestures:
			if gesture.Label != "click" && gesture.Label != "type" {
				t.Fatalf("unsafe gesture: %+v", gesture)
			}
		case <-time.After(time.Second):
			t.Fatal("missing gesture")
		}
	}
	if err := d.SetControlOwner("manual"); err != nil {
		t.Fatal(err)
	}
	if err := d.SetControlOwner("agent"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Screenshot(ctx); err != nil {
		t.Fatal(err)
	}
	if d.CachedState().ObservationNeeded {
		t.Fatal("screenshot did not acknowledge handback")
	}
}

func TestHostDesktopTakeoverCancelsInputWithoutFreezingFrames(t *testing.T) {
	f := &hostTestDriver{block: make(chan struct{}), started: make(chan struct{})}
	d := newHostTestDesktop(t, f)
	result := make(chan error, 1)
	go func() {
		_, err := d.ExecuteAction(context.Background(), v1.DesktopAction{Kind: "click"})
		result <- err
	}()
	<-f.started
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	frames := make(chan struct{}, 1)
	castDone := make(chan error, 1)
	go func() {
		castDone <- d.StartScreencast(ctx, 60, 1280, 720, func([]byte, int, int) error { frames <- struct{}{}; return nil })
	}()
	select {
	case <-frames:
	case <-time.After(time.Second):
		t.Fatal("input blocked live capture")
	}
	if err := d.SetControlOwner("manual"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if !errors.Is(err, ErrManualControl) {
			t.Fatalf("cancel result: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("takeover did not cancel input")
	}
	if f.injections.Load() != 0 || f.releases.Load() != 1 {
		t.Fatal("takeover must release and fence input")
	}
	cancel()
	<-castDone
}

func TestHostDesktopSharedCaptureDedupCacheAndDisplayFence(t *testing.T) {
	f := &hostTestDriver{}
	d := newHostTestDesktop(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	frames := make(chan struct{}, 20)
	done := make(chan error, 2)
	cast := func() {
		done <- d.StartScreencast(ctx, 60, 1280, 720, func([]byte, int, int) error { frames <- struct{}{}; return nil })
	}
	go cast()
	select {
	case <-frames:
	case <-time.After(time.Second):
		t.Fatal("missing first frame")
	}
	go cast()
	select {
	case <-frames:
	case <-time.After(time.Second):
		t.Fatal("missing cached frame")
	}
	select {
	case <-frames:
		t.Fatal("idle screen repeated")
	case <-time.After(260 * time.Millisecond):
	}
	if f.encodes.Load() != 1 {
		t.Fatalf("idle encoded %d times", f.encodes.Load())
	}
	f.version.Add(1)
	for range 2 {
		select {
		case <-frames:
		case <-time.After(time.Second):
			t.Fatal("fanout missing")
		}
	}
	if _, err := d.ExecuteAction(ctx, v1.DesktopAction{Kind: "select_display", DisplayID: "display-2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecuteAction(ctx, v1.DesktopAction{Kind: "click"}); !errors.Is(err, ErrObservationRequired) {
		t.Fatalf("display fence: %v", err)
	}
	if _, _, _, _, err := d.ScreenshotDisplay(ctx, "display-1"); err != nil {
		t.Fatal(err)
	}
	if !d.CachedState().ObservationNeeded {
		t.Fatal("different display cleared observation")
	}
	if _, err := d.Screenshot(ctx); err != nil {
		t.Fatal(err)
	}
	if d.CachedState().ObservationNeeded {
		t.Fatal("selected display not acknowledged")
	}
	cancel()
	<-done
	<-done
}
