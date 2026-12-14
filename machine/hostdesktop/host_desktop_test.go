package hostdesktop

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"math"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func hostTestDisplays() []v1.DesktopDisplay {
	return []v1.DesktopDisplay{
		{ID: "display-1", Primary: true, Width: 2560, Height: 1440, DPI: 96, ScaleFactor: 1.0},
		{ID: "display-2", X: -2560, Width: 2560, Height: 1440, DPI: 144, ScaleFactor: 1.5},
	}
}

func TestHostDesktopCoordinateMapping(t *testing.T) {
	for _, tc := range []struct {
		name    string
		display int
		x, y    float64
		px, py  int
		nx, ny  int32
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
			nx, ny, px, py, err := mapDesktopPointToVirtualDesktop(tc.x, tc.y, "frame", 1280, 720, hostTestDisplays()[tc.display], -2560, 0, 5120, 1440)
			if err != nil {
				t.Fatal(err)
			}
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
	mu               sync.Mutex
	err              error
	displaysErr      error
	customDisplays   []v1.DesktopDisplay
	block            chan struct{}
	started          chan struct{}
	captures         atomic.Int32
	encodes          atomic.Int32
	injections       atomic.Int32
	releases         atomic.Int32
	version          atomic.Uint64
	observeStarted   chan struct{}
	observeContinue  chan struct{}
	dynamicFrameSize bool
	realPNG          bool
	lastCapW         int
	lastCapH         int
	lastCapQuality   int
}

func (f *hostTestDriver) displays() ([]v1.DesktopDisplay, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.displaysErr != nil {
		return nil, f.displaysErr
	}
	if f.customDisplays != nil {
		return append([]v1.DesktopDisplay{}, f.customDisplays...), nil
	}
	return hostTestDisplays(), nil
}

func (f *hostTestDriver) windows([]v1.DesktopDisplay) (*v1.DesktopWindow, []v1.DesktopWindow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return &v1.DesktopWindow{ID: "0x123", Title: "Fixture", Active: true}, []v1.DesktopWindow{}, f.err
}

func (f *hostTestDriver) capture(ctx context.Context, display v1.DesktopDisplay, w, h int, format string, quality int, previous *uint64) (hostDesktopFrame, error) {
	if f.observeStarted != nil {
		close(f.observeStarted)
		select {
		case <-ctx.Done():
			return hostDesktopFrame{}, ctx.Err()
		case <-f.observeContinue:
		}
	}
	f.captures.Add(1)
	f.mu.Lock()
	err := f.err
	dynamicSize := f.dynamicFrameSize
	realPNG := f.realPNG
	f.lastCapW, f.lastCapH, f.lastCapQuality = w, h, quality
	f.mu.Unlock()
	if err != nil {
		return hostDesktopFrame{}, err
	}
	outW, outH := 1280, 720
	if dynamicSize {
		outW, outH = hostFrameSize(display.Width, display.Height, w, h)
	}
	frame := hostDesktopFrame{width: outW, height: outH, hash: f.version.Load()}
	if previous == nil || *previous != frame.hash {
		if realPNG && format == "png" {
			frame.data = encodeTestPNG(outW, outH)
		} else {
			frame.data = []byte("frame")
		}
		f.encodes.Add(1)
	}
	return frame, nil
}

func encodeTestPNG(width, height int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			img.SetRGBA(x, y, color.RGBA{R: uint8(x % 256), G: uint8(y % 256), B: 128, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		panic(err)
	}
	return buf.Bytes()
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

func TestHostDesktopCancelQueuedAndActiveScreenshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &hostTestDriver{observeStarted: make(chan struct{})}
		d := newHostTestDesktop(t, f)
		start := func() (context.CancelFunc, <-chan error) {
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() {
				_, err := d.Screenshot(ctx)
				done <- err
			}()
			return cancel, done
		}
		cancel, active := start()
		defer cancel()
		<-f.observeStarted
		unqueue, queued := start()
		synctest.Wait()
		unqueue()
		if err := <-queued; !errors.Is(err, context.Canceled) {
			t.Fatalf("queued capture: %v", err)
		}
		cancel()
		if err := <-active; !errors.Is(err, context.Canceled) {
			t.Fatalf("active capture: %v", err)
		}
		f.observeStarted = make(chan struct{})
		stop, closing := start()
		defer stop()
		<-f.observeStarted
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		if err := <-closing; !errors.Is(err, context.Canceled) || f.captures.Load() != 0 {
			t.Fatalf("capture at close: %v, completed %d", err, f.captures.Load())
		}
	})
}

func TestHostDesktopCaptureRevocation(t *testing.T) {
	for _, failure := range []error{ErrDesktopCapturePermissionRequired, ErrDesktopLocked} {
		t.Run(failure.Error(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d, f := newHostAccessibilityTestDesktop(t, &hostAccessibilityTestEngine{})
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if _, err := d.SnapshotWithQuery(ctx, DesktopElementQuery{IncludeTree: true}); err != nil {
					t.Fatal(err)
				}
				var control *DesktopScreencastControl
				frames := make(chan (<-chan struct{}), 4)
				done := make(chan error, 1)
				go func() {
					done <- d.StartDisplayScreencastWithControl(ctx, 60, 1280, 720,
						func(c *DesktopScreencastControl) { control = c },
						func([]byte, int, int, string) error { frames <- control.FrameInvalidated(); return nil })
				}()
				synctest.Wait()
				if len(frames) != 1 {
					t.Fatal("no initial frame")
				}
				expired := <-frames
				pref := normalizeDesktopViewerPref(60, 1280, 720)
				slow, _ := d.addViewer(&pref)
				defer d.removeViewer(slow)
				if len(slow) != 1 {
					t.Fatal("missing queued frame")
				}
				f.mu.Lock()
				f.err = errors.Join(errors.New("capture"), failure)
				f.mu.Unlock()
				if _, err := d.Screenshot(ctx); !errors.Is(err, failure) {
					t.Fatalf("denied capture: %v", err)
				}
				select {
				case <-expired:
				default:
					t.Fatal("buffered frame still valid")
				}
				late, _ := d.addViewer(&pref)
				defer d.removeViewer(late)
				if len(slow) != 0 || len(late) != 0 {
					t.Fatal("old frame remained queued or cached")
				}
				if _, err := d.resolveDesktopElement("e1"); !errors.Is(err, ErrDesktopElementStale) {
					t.Fatalf("revoked ref: %v", err)
				}
				if _, err := d.ExecuteAction(ctx, v1.DesktopAction{Kind: "wait"}); !errors.Is(err, failure) {
					t.Fatalf("unavailable: %v", err)
				}
				f.mu.Lock()
				f.err = nil
				f.mu.Unlock()
				d.refreshDesktopWindows()
				if s := d.CachedState(); !s.DesktopLocked || !s.ObservationNeeded || s.ActiveWindow != nil || s.ObservationID != "" {
					t.Fatalf("metadata restored revoked observation: %+v", s)
				}
				// The hash is identical. No unsuccessful cast tick intervenes.
				time.Sleep(100 * time.Millisecond)
				synctest.Wait()
				if len(frames) != 1 || len(slow) != 1 || len(late) != 1 || f.encodes.Load() != 2 {
					t.Fatal("first recovered frame was deduplicated or lost")
				}
				if s := d.CachedState(); s.DesktopLocked || !s.ObservationNeeded {
					t.Fatalf("viewer recovery cleared observation fence: %+v", s)
				}
				if s, err := d.Snapshot(ctx); err != nil || s.ObservationNeeded || s.ActiveWindow == nil {
					t.Fatalf("new observation: %+v, %v", s, err)
				}
				cancel()
				if err := <-done; !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
			})
		})
	}
}

func TestHostDesktopObservationFailuresStayUnavailable(t *testing.T) {
	f := &hostTestDriver{}
	d := newHostTestDesktop(t, f)
	f.mu.Lock()
	f.displaysErr = ErrDesktopLocked
	f.mu.Unlock()
	if _, err := d.Snapshot(t.Context()); !errors.Is(err, ErrDesktopLocked) {
		t.Fatalf("topology lock ignored: %v", err)
	}
	f.mu.Lock()
	f.displaysErr = nil
	f.err = errors.New("transient")
	f.mu.Unlock()
	d.refreshDesktopWindows()
	if _, err := d.Screenshot(t.Context()); err == nil || !d.CachedState().DesktopLocked {
		t.Fatalf("transient capture failure unlocked session: %v", err)
	}
	f.mu.Lock()
	f.err = ErrDesktopCapturePermissionRequired
	f.mu.Unlock()
	if _, err := d.Snapshot(t.Context()); !errors.Is(err, ErrDesktopCapturePermissionRequired) || !d.CachedState().DesktopLocked {
		t.Fatalf("permission failure unlocked session: %v", err)
	}
	f.mu.Lock()
	f.err = nil
	f.mu.Unlock()
	if _, err := d.Screenshot(t.Context()); err != nil || d.CachedState().ObservationNeeded || d.CachedState().DesktopLocked {
		t.Fatalf("new full observation failed: %v", err)
	}
}

func TestHostDesktopStaleCaptureAfterDenial(t *testing.T) {
	f := &hostTestDriver{observeStarted: make(chan struct{}), observeContinue: make(chan struct{})}
	d := newHostTestDesktop(t, f)
	done := make(chan error, 1)
	go func() {
		data, err := d.Screenshot(t.Context())
		if len(data) != 0 {
			t.Error("returned screenshot after revocation")
		}
		done <- err
	}()
	<-f.observeStarted
	f.mu.Lock()
	f.err = ErrDesktopCapturePermissionRequired
	f.mu.Unlock()
	d.refreshDesktopWindows()
	f.mu.Lock()
	f.err = nil
	f.mu.Unlock()
	close(f.observeContinue)
	if err := <-done; !errors.Is(err, ErrDesktopCapturePermissionRequired) || !d.CachedState().DesktopLocked {
		t.Fatalf("late screenshot crossed revocation: %v", err)
	}
}

func TestHostDesktopStaleQueryAfterRecovery(t *testing.T) {
	engine := &hostAccessibilityTestEngine{queryStarted: make(chan struct{}), queryContinue: make(chan struct{})}
	d, f := newHostAccessibilityTestDesktop(t, engine)
	done := make(chan error, 1)
	go func() {
		_, err := d.SnapshotWithQuery(t.Context(), DesktopElementQuery{IncludeTree: true})
		done <- err
	}()
	<-engine.queryStarted
	f.mu.Lock()
	f.err = ErrDesktopCapturePermissionRequired
	f.mu.Unlock()
	if _, err := d.Screenshot(t.Context()); !errors.Is(err, ErrDesktopCapturePermissionRequired) {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.err = nil
	f.mu.Unlock()
	if _, _, _, _, err := d.ScreenshotDisplay(t.Context(), "display-2"); err != nil {
		t.Fatal(err)
	}
	close(engine.queryContinue)
	if err := <-done; !errors.Is(err, ErrDesktopElementStale) || !d.CachedState().ObservationNeeded {
		t.Fatalf("late query cleared fence: %v", err)
	}
	if _, err := d.resolveDesktopElement("e1"); !errors.Is(err, ErrDesktopElementStale) {
		t.Fatalf("late query restored reference: %v", err)
	}
}

func TestHostDesktopStaleScreencastAfterDenial(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &hostTestDriver{observeStarted: make(chan struct{}), observeContinue: make(chan struct{})}
		d := newHostTestDesktop(t, f)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			done <- d.StartScreencast(ctx, 60, 1280, 720, func([]byte, int, int) error {
				t.Error("published an in-flight frame after revocation")
				return nil
			})
		}()
		<-f.observeStarted
		f.mu.Lock()
		f.err = ErrDesktopCapturePermissionRequired
		f.mu.Unlock()
		d.refreshDesktopWindows()
		f.mu.Lock()
		f.err = nil
		f.mu.Unlock()
		close(f.observeContinue)
		synctest.Wait()
		if !d.CachedState().DesktopLocked || d.castLast != nil {
			t.Error("stale stream restored the desktop")
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}

func TestHostDesktopSnapshotDuringFirstRecoveredFrame(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &hostTestDriver{observeStarted: make(chan struct{}), observeContinue: make(chan struct{})}
		d := newHostTestDesktop(t, f)
		d.setDesktopLocked(true)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		frames := make(chan struct{}, 1)
		done := make(chan error, 1)
		go func() {
			done <- d.StartScreencast(ctx, 60, 1280, 720, func([]byte, int, int) error {
				frames <- struct{}{}
				return nil
			})
		}()
		<-f.observeStarted
		_, err := d.Snapshot(ctx)
		close(f.observeContinue)
		synctest.Wait()
		if err != nil || len(frames) != 1 || d.CachedState().ObservationNeeded {
			t.Errorf("concurrent recovery lost the first frame or observation: %v", err)
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}

type changingCapability struct {
	hostAccessibilityTestEngine
	supported bool
	reading   chan struct{}
	resume    chan struct{}
	closed    atomic.Bool
}

func (a *changingCapability) info() v1.DesktopAccessibilityInfo {
	if a.reading != nil {
		close(a.reading)
		<-a.resume
	}
	return v1.DesktopAccessibilityInfo{Engine: "fixture", Supported: a.supported}
}

func (a *changingCapability) close() error { a.closed.Store(true); return nil }

func TestHostDesktopCapabilityRefreshAndClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := newHostTestDesktop(t, &hostTestDriver{})
		a := &changingCapability{supported: true}
		d.a11y = a
		s, err := d.SnapshotWithQuery(t.Context(), DesktopElementQuery{IncludeTree: true})
		if err != nil || !s.Accessibility.Supported || !d.CachedState().Accessibility.Supported {
			t.Fatalf("grant missing: %+v, %v", s.Accessibility, err)
		}
		a.supported = false
		s, err = d.Snapshot(t.Context())
		if err != nil || s.Accessibility.Supported || d.CachedState().Accessibility.Supported {
			t.Fatalf("revocation missing: %+v, %v", s.Accessibility, err)
		}
		a.reading, a.resume = make(chan struct{}), make(chan struct{})
		a.supported = true
		result := make(chan error, 1)
		go func() { _, err := d.Snapshot(t.Context()); result <- err }()
		<-a.reading
		closed := make(chan error, 1)
		go func() { closed <- d.Close() }()
		<-d.ctx.Done()
		if a.closed.Load() {
			t.Error("driver closed during info read")
		}
		close(a.resume)
		if err := <-result; err == nil || d.CachedState().Accessibility.Supported {
			t.Fatalf("snapshot committed after close: %v", err)
		}
		if err := <-closed; err != nil || !a.closed.Load() {
			t.Fatalf("close: %v", err)
		}
	})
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

func (d *HostDesktop) setDesktopLocked(locked bool) {
	if locked {
		d.setDesktopUnavailableAtRevision(ErrDesktopLocked, d.desktopObservationFence().revision)
		return
	}
	d.lease.Lock()
	d.clearDesktopUnavailableLocked()
	d.lease.Unlock()
}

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

func TestHostDesktopOperationKeepsCallerDeadlineAndCancellation(t *testing.T) {
	d := newHostTestDesktop(t, &hostTestDriver{})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	op, done, err := d.desktopOperation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	want, _ := ctx.Deadline()
	if got, ok := op.Deadline(); !ok || !got.Equal(want) {
		t.Fatalf("operation deadline = %v, want %v", got, want)
	}
	cancel()
	if !errors.Is(op.Err(), context.Canceled) {
		t.Fatal("desktop dispatch did not see caller cancellation synchronously")
	}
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
	for _, tc := range []struct {
		owner   string
		kind    error
		message string
	}{
		{"manual", ErrManualControl, "desktop is under manual control"},
		{"agent", ErrObservationRequired, "desktop view changed; capture a fresh snapshot or screenshot first"},
	} {
		if err := d.SetControlOwner(tc.owner); err != nil {
			t.Fatal(err)
		}
		_, err := d.ExecuteAction(ctx, v1.DesktopAction{Kind: "click"})
		if !errors.Is(err, tc.kind) || err.Error() != tc.message {
			t.Fatalf("owner %s: got %v, want %q", tc.owner, err, tc.message)
		}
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

type hostRegionTestDriver struct {
	*hostTestDriver
	lastCrop *v1.DesktopRect
}

func (f *hostRegionTestDriver) captureRegion(ctx context.Context, display v1.DesktopDisplay, crop *v1.DesktopRect, w, h int, format string, quality int, previous *uint64) (hostDesktopFrame, error) {
	f.mu.Lock()
	if crop != nil {
		c := *crop
		f.lastCrop = &c
	} else {
		f.lastCrop = nil
	}
	f.lastCapW, f.lastCapH, f.lastCapQuality = w, h, quality
	f.mu.Unlock()
	if crop == nil {
		return f.capture(ctx, display, w, h, format, quality, previous)
	}
	outW, outH := hostFrameSize(crop.Width, crop.Height, w, h)
	return hostDesktopFrame{data: encodeTestPNG(outW, outH), width: outW, height: outH, hash: f.version.Load()}, nil
}

func TestHostDesktopDynamicTopologyRefresh(t *testing.T) {
	engine := &hostAccessibilityTestEngine{}
	physical := &hostTestDriver{customDisplays: hostTestDisplays()}
	d, err := newHostDesktop(context.Background(), HostDesktopOptions{}, &hostAccessibilityTestDriver{hostTestDriver: physical, semantic: engine})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, states := d.SubscribeEvents(ctx)
	if _, err := d.SnapshotWithQuery(ctx, DesktopElementQuery{IncludeTree: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-states:
	case <-time.After(time.Second):
		t.Fatal("missing snapshot state")
	}

	// Unchanged topology is a zero-broadcast no-op.
	if d.refreshDesktopTopology() {
		t.Fatal("unchanged topology reported changed")
	}
	select {
	case <-states:
		t.Fatal("unchanged topology fired state notification")
	case <-time.After(40 * time.Millisecond):
	}

	// Resolution and DPI/ScaleFactor change on active display invalidates elements and bumps revision.
	physical.mu.Lock()
	physical.customDisplays = []v1.DesktopDisplay{
		{ID: "display-1", Primary: true, Width: 3840, Height: 2160, DPI: 144, ScaleFactor: 1.5},
		{ID: "display-2", X: -2560, Width: 2560, Height: 1440, DPI: 96, ScaleFactor: 1.0},
	}
	physical.mu.Unlock()
	if !d.refreshDesktopTopology() {
		t.Fatal("resolution/DPI change was not detected")
	}
	select {
	case <-states:
	case <-time.After(time.Second):
		t.Fatal("topology change did not notify subscribers")
	}
	state := d.CachedState()
	if !state.ObservationNeeded || state.Displays[0].Width != 3840 || state.Displays[0].ScaleFactor != 1.5 {
		t.Fatalf("unexpected state after resize: %+v", state)
	}
	if _, err := d.resolveDesktopElement("e1"); !errors.Is(err, ErrDesktopElementStale) {
		t.Fatalf("elements not invalidated on topology change: %v", err)
	}

	// Select secondary monitor, then unplug it -> falls back to primary.
	if _, err := d.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ExecuteAction(ctx, v1.DesktopAction{Kind: "select_display", DisplayID: "display-2"}); err != nil {
		t.Fatal(err)
	}
	if d.CachedState().DisplayID != "display-2" {
		t.Fatal("did not switch to display-2")
	}
	physical.mu.Lock()
	physical.customDisplays = []v1.DesktopDisplay{
		{ID: "display-1", Primary: true, Width: 1920, Height: 1200, DPI: 120, ScaleFactor: 1.25},
	}
	physical.mu.Unlock()
	if !d.refreshDesktopTopology() {
		t.Fatal("monitor removal not detected")
	}
	state = d.CachedState()
	if state.DisplayID != "display-1" || state.Width != 1280 || state.Height != 800 || !state.ObservationNeeded {
		t.Fatalf("fallback to primary failed: %+v", state)
	}

	// Transient error preserves displays; ErrDesktopLocked marks locked.
	physical.mu.Lock()
	physical.displaysErr = errors.New("transient")
	physical.mu.Unlock()
	if d.refreshDesktopTopology() || len(d.CachedState().Displays) != 1 {
		t.Fatal("transient error corrupted displays")
	}
	physical.mu.Lock()
	physical.displaysErr = ErrDesktopLocked
	physical.mu.Unlock()
	if d.refreshDesktopTopology() || !d.CachedState().DesktopLocked {
		t.Fatal("locked display error did not set DesktopLocked")
	}

	// Hotplug new display-3 and select it directly via selectDesktopDisplay.
	physical.mu.Lock()
	physical.displaysErr = nil
	physical.customDisplays = []v1.DesktopDisplay{
		{ID: "display-1", Primary: true, Width: 1920, Height: 1200, DPI: 96, ScaleFactor: 1.0},
		{ID: "display-3", X: 1920, Width: 3840, Height: 2160, DPI: 192, ScaleFactor: 2.0},
	}
	physical.mu.Unlock()
	if _, err := d.Snapshot(ctx); err != nil {
		t.Fatal(err)
	}
	// Mutate display-3 dimensions right before select_display to verify fresh topology is used.
	physical.mu.Lock()
	physical.customDisplays[1].Width, physical.customDisplays[1].Height = 2560, 1600
	physical.mu.Unlock()
	if _, err := d.ExecuteAction(ctx, v1.DesktopAction{Kind: "select_display", DisplayID: "display-3"}); err != nil {
		t.Fatalf("select_display after hotplug change: %v", err)
	}
	state = d.CachedState()
	if state.DisplayID != "display-3" || state.Width != 1280 || state.Height != 800 {
		t.Fatalf("select_display used stale dimensions: %+v", state)
	}
}

func TestHostDesktopCoordinateNormalizationAllSpaces(t *testing.T) {
	primary := v1.DesktopDisplay{ID: "display-1", Primary: true, X: 0, Y: 0, Width: 3840, Height: 2160}
	secondary := v1.DesktopDisplay{ID: "display-2", X: -3840, Y: 0, Width: 3840, Height: 2160}
	vx, vy, vw, vh := -3840, 0, 7680, 2160

	for _, tc := range []struct {
		name           string
		display        v1.DesktopDisplay
		space          string
		x, y           float64
		wantPX, wantPY int
	}{
		{"frame primary center", primary, "frame", 640, 360, 1920, 1080},
		{"frame default negative center", secondary, "", 640, 360, -1920, 1080},
		{"norm1000 primary origin", primary, "normalized_1000", 0, 0, 0, 0},
		{"norm1000 primary center", primary, "normalized_1000", 500, 500, 1920, 1080},
		{"norm1000 primary max", primary, "normalized_1000", 1000, 1000, 3839, 2159},
		{"norm1000 negative origin", secondary, "normalized_1000", 0, 0, -3840, 0},
		{"norm1000 negative max", secondary, "normalized_1000", 1000, 1000, -1, 2159},
		{"norm primary origin", primary, "normalized", 0.0, 0.0, 0, 0},
		{"norm primary center", primary, "normalized", 0.5, 0.5, 1920, 1080},
		{"norm primary max", primary, "normalized", 1.0, 1.0, 3839, 2159},
		{"norm negative quarter", secondary, "normalized", 0.25, 0.75, -2880, 1619},
		{"screen negative", secondary, "screen", -1920.4, 1080.6, -1920, 1081},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nx, ny, px, py, err := mapDesktopPointToVirtualDesktop(tc.x, tc.y, tc.space, 1280, 720, tc.display, vx, vy, vw, vh)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if px != tc.wantPX || py != tc.wantPY {
				t.Fatalf("phys (%d,%d), want (%d,%d)", px, py, tc.wantPX, tc.wantPY)
			}
			wantNX, wantNY := hostNormalizePixel(tc.wantPX, vx, vw), hostNormalizePixel(tc.wantPY, vy, vh)
			if nx != wantNX || ny != wantNY {
				t.Fatalf("virtual (%d,%d), want (%d,%d)", nx, ny, wantNX, wantNY)
			}
		})
	}

	// Reject NaN, Inf, out-of-range, and unknown coordSpace.
	for _, tc := range []struct {
		space string
		x, y  float64
	}{
		{"normalized", -0.01, 0.5},
		{"normalized", 1.01, 0.5},
		{"normalized_1000", -1, 500},
		{"normalized_1000", 500, 1001},
		{"frame", 100001, 0},
		{"screen", math.NaN(), 0},
		{"normalized", math.Inf(1), 0},
		{"unknown", 0, 0},
	} {
		if _, _, err := resolveDesktopPoint(tc.x, tc.y, tc.space, 1280, 720, primary); err == nil {
			t.Fatalf("accepted invalid point space=%q (%v,%v)", tc.space, tc.x, tc.y)
		}
		if validateHostAction(v1.DesktopAction{Kind: "click", CoordSpace: tc.space, X: tc.x, Y: tc.y}) == nil {
			t.Fatalf("validateHostAction accepted invalid space=%q (%v,%v)", tc.space, tc.x, tc.y)
		}
	}

	// Drag interpolation in physical coordinates across negative display.
	sx, sy, err := resolveDesktopPoint(0.25, 0.25, "normalized", 1280, 720, secondary)
	if err != nil {
		t.Fatal(err)
	}
	ex, ey, err := resolveDesktopPoint(0.75, 0.75, "normalized", 1280, 720, secondary)
	if err != nil {
		t.Fatal(err)
	}
	mx, my := hostInterpolateDragPoint(sx, sy, ex, ey, 6, 12)
	if mx != -1920 || my != 1080 {
		t.Fatalf("drag midpoint (%d,%d), want (-1920,1080)", mx, my)
	}

	// Normalized gesture points across all spaces.
	for _, tc := range []struct {
		space string
		x, y  float64
		wantX float64
		wantY float64
	}{
		{"normalized", 0.25, 0.75, 0.25, 0.75},
		{"normalized_1000", 250, 750, 0.25, 0.75},
		{"frame", 320, 540, 0.25, 0.75},
		{"screen", -2880, 1620, 0.25, 0.75},
	} {
		pt, ok := desktopPointNormalized(tc.x, tc.y, tc.space, 1280, 720, secondary)
		if !ok || math.Abs(pt.X-tc.wantX) > 1e-9 || math.Abs(pt.Y-tc.wantY) > 1e-9 {
			t.Fatalf("gesture point %s: %+v ok=%t", tc.space, pt, ok)
		}
	}
	if _, ok := desktopPointNormalized(500, 500, "screen", 1280, 720, secondary); ok {
		t.Fatal("off-display screen point should not emit normalized gesture point")
	}
}

func TestHostDesktopNormalizedGestureOnPointerAction(t *testing.T) {
	f := &hostTestDriver{}
	d := newHostTestDesktop(t, f)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gestures, _ := d.SubscribeEvents(ctx)
	if _, err := d.ExecuteAction(ctx, v1.DesktopAction{Kind: "click", CoordSpace: "normalized_1000", X: 250, Y: 500}); err != nil {
		t.Fatal(err)
	}
	g := <-gestures
	if g.CoordSpace != "normalized" || g.Point == nil || g.Point.X != 0.25 || g.Point.Y != 0.5 {
		t.Fatalf("normalized gesture: %+v (point=%+v)", g, g.Point)
	}
}

func TestHostDesktopViewportNegotiationDoesNotDisruptAI(t *testing.T) {
	engine := &hostAccessibilityTestEngine{}
	physical := &hostTestDriver{dynamicFrameSize: true}
	d, err := newHostDesktop(context.Background(), HostDesktopOptions{}, &hostAccessibilityTestDriver{hostTestDriver: physical, semantic: engine})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx := context.Background()
	beforeState, err := d.SnapshotWithQuery(ctx, DesktopElementQuery{IncludeTree: true})
	if err != nil {
		t.Fatal(err)
	}
	d.lease.RLock()
	beforeRev := d.displayRevision
	d.lease.RUnlock()

	type frameSize struct{ w, h int }
	v1Ctx, v1Cancel := context.WithCancel(ctx)
	defer v1Cancel()
	v1Frames := make(chan frameSize, 10)
	v1CtrlCh := make(chan *DesktopScreencastControl, 1)
	v1Done := make(chan error, 1)
	go func() {
		v1Done <- d.StartDisplayScreencastWithControl(v1Ctx, 60, 1280, 720,
			func(ctrl *DesktopScreencastControl) { v1CtrlCh <- ctrl },
			func(_ []byte, w, h int, _ string) error { v1Frames <- frameSize{w, h}; return nil },
		)
	}()
	v1Ctrl := <-v1CtrlCh
	initial := <-v1Frames
	if initial.w != 1280 || initial.h != 720 {
		t.Fatalf("initial frame: %+v", initial)
	}

	// Upgrade viewer 1 beyond 2560x1440 -> clamped to 2560x1440.
	v1Ctrl.SetViewport(80, 3840, 2160)
	waitFrame := func(ch <-chan frameSize, wantW, wantH int) {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case got := <-ch:
				if got.w == wantW && got.h == wantH {
					return
				}
			case <-deadline:
				t.Fatalf("timed out waiting for frame %dx%d", wantW, wantH)
			}
		}
	}
	waitFrame(v1Frames, 2560, 1440)

	// Connect viewer 2 with smaller preference (640x360) -> max stays 2560x1440.
	v2Ctx, v2Cancel := context.WithCancel(ctx)
	defer v2Cancel()
	v2Frames := make(chan frameSize, 10)
	v2Done := make(chan error, 1)
	go func() {
		v2Done <- d.StartDisplayScreencast(v2Ctx, 50, 640, 360, func(_ []byte, w, h int, _ string) error {
			v2Frames <- frameSize{w, h}
			return nil
		})
	}()
	waitFrame(v2Frames, 2560, 1440)

	// Disconnect viewer 1 -> stream automatically downgrades to viewer 2's 640x360!
	v1Cancel()
	<-v1Done
	waitFrame(v2Frames, 640, 360)

	// Viewer settings are independent of session geometry and accessibility refs.
	afterState := d.CachedState()
	d.lease.RLock()
	afterRev := d.displayRevision
	d.lease.RUnlock()
	if afterState.ObservationNeeded || afterState.Width != beforeState.Width || afterState.Height != beforeState.Height || afterRev != beforeRev {
		t.Fatalf("viewport negotiation disrupted AI state: before=%+v (rev %d) after=%+v (rev %d)", beforeState, beforeRev, afterState, afterRev)
	}
	if _, err := d.ExecuteAction(ctx, v1.DesktopAction{Kind: "invoke", Ref: beforeState.Elements[0].Ref}); err != nil {
		t.Fatalf("element ref invalidated by viewport change: %v", err)
	}

	// Decoupled AI screenshot ignores the narrow 640x360 viewer!
	shot, err := d.ScreenshotWithOptions(ctx, DesktopScreenshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if shot.Width != 1280 || shot.Height != 720 || shot.DisplayWidth != 2560 || shot.DisplayHeight != 1440 || shot.ScaleFactor != 1.0 {
		t.Fatalf("AI screenshot affected by narrow viewer: %+v", shot)
	}
	v2Cancel()
	<-v2Done
}

func TestHostDesktopScreenshotOptionsAndRegionZoom(t *testing.T) {
	// 1. Native region capturer path.
	base := &hostTestDriver{dynamicFrameSize: true, realPNG: true}
	driver := &hostRegionTestDriver{hostTestDriver: base}
	d, err := newHostDesktop(context.Background(), HostDesktopOptions{}, driver)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx := context.Background()
	if err := d.SetControlOwner("manual"); err != nil {
		t.Fatal(err)
	}
	if err := d.SetControlOwner("agent"); err != nil {
		t.Fatal(err)
	}

	region := &v1.DesktopRect{X: 250, Y: 250, Width: 500, Height: 500}
	res, err := d.ScreenshotWithOptions(ctx, DesktopScreenshotOptions{DisplayID: "display-2", MaxWidth: 1920, MaxHeight: 1080, Region: region})
	if err != nil {
		t.Fatal(err)
	}
	wantCrop := &v1.DesktopRect{X: -1920, Y: 360, Width: 1280, Height: 720}
	if !reflect.DeepEqual(driver.lastCrop, wantCrop) {
		t.Fatalf("physical crop %+v, want %+v", driver.lastCrop, wantCrop)
	}
	if res.Width != 1280 || res.Height != 720 || res.DisplayID != "display-2" || res.DisplayWidth != 2560 || res.DisplayHeight != 1440 || res.ScaleFactor != 1.5 || !reflect.DeepEqual(res.Region, region) {
		t.Fatalf("region screenshot result: %+v", res)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(res.PNG))
	if err != nil || format != "png" || cfg.Width != 1280 || cfg.Height != 720 {
		t.Fatalf("decoded region PNG: %+v %s %v", cfg, format, err)
	}
	// Cropped screenshot must NOT acknowledge observationNeeded or overwrite session size!
	if !d.CachedState().ObservationNeeded {
		t.Fatal("region screenshot cleared observationNeeded")
	}
	if _, err := d.ScreenshotWithOptions(ctx, DesktopScreenshotOptions{Region: region}); err != nil {
		t.Fatal(err)
	}
	if !d.CachedState().ObservationNeeded || d.CachedState().Width != 1280 || d.CachedState().Height != 720 {
		t.Fatalf("active-display region zoom mutated state: %+v", d.CachedState())
	}

	// Full-display screenshot with custom MaxWidth acknowledges observation and updates frame size.
	fullRes, err := d.ScreenshotWithOptions(ctx, DesktopScreenshotOptions{MaxWidth: 1920, MaxHeight: 1080})
	if err != nil {
		t.Fatal(err)
	}
	if fullRes.Width != 1920 || fullRes.Height != 1080 || d.CachedState().ObservationNeeded || d.CachedState().Width != 1920 {
		t.Fatalf("full high-res screenshot: %+v state=%+v", fullRes, d.CachedState())
	}

	// 2. Fallback PNG cropping for drivers without hostDesktopRegionCapturer.
	fallbackDriver := &hostTestDriver{dynamicFrameSize: true, realPNG: true}
	dFallback := newHostTestDesktop(t, fallbackDriver)
	fbRes, err := dFallback.ScreenshotWithOptions(ctx, DesktopScreenshotOptions{Region: &v1.DesktopRect{X: 0, Y: 0, Width: 500, Height: 500}})
	if err != nil {
		t.Fatal(err)
	}
	cfg, format, err = image.DecodeConfig(bytes.NewReader(fbRes.PNG))
	if err != nil || format != "png" || cfg.Width != 640 || cfg.Height != 360 || fbRes.Width != 640 || fbRes.Height != 360 {
		t.Fatalf("fallback cropped PNG: %+v %s %v (res=%+v)", cfg, format, err, fbRes)
	}

	// 3. Invalid options rejected.
	for _, invalid := range []DesktopScreenshotOptions{
		{MaxWidth: 100},
		{MaxWidth: 4000},
		{MaxHeight: 100},
		{MaxHeight: 3000},
		{Region: &v1.DesktopRect{X: -1, Y: 0, Width: 100, Height: 100}},
		{Region: &v1.DesktopRect{X: 0, Y: 0, Width: 0, Height: 100}},
		{Region: &v1.DesktopRect{X: 600, Y: 0, Width: 500, Height: 100}},
		{Region: &v1.DesktopRect{X: 0, Y: 600, Width: 100, Height: 500}},
	} {
		if _, err := d.ScreenshotWithOptions(ctx, invalid); err == nil {
			t.Fatalf("accepted invalid screenshot options: %+v", invalid)
		}
	}
}
