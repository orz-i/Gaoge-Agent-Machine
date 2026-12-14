package hostdesktop

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

type hostAccessibilityTestDriver struct {
	*hostTestDriver
	semantic *hostAccessibilityTestEngine
}

func (f *hostAccessibilityTestDriver) accessibility() hostDesktopAccessibilityDriver {
	return f.semantic
}

func (f *hostAccessibilityTestDriver) execute(ctx context.Context, action v1.DesktopAction, display v1.DesktopDisplay, fw, fh int, dispatch func(func() error) error) error {
	f.semantic.mu.Lock()
	f.semantic.lastAction = action
	f.semantic.mu.Unlock()
	return f.hostTestDriver.execute(ctx, action, display, fw, fh, dispatch)
}

type hostAccessibilityTestEngine struct {
	mu                            sync.Mutex
	elementErr, backgroundErr     error
	elementCalls, backgroundCalls int
	queryStarted, queryContinue   chan struct{}
	lastAction                    v1.DesktopAction
}

func (*hostAccessibilityTestEngine) info() v1.DesktopAccessibilityInfo {
	return v1.DesktopAccessibilityInfo{Supported: true, Engine: "atspi", BackgroundDispatch: true}
}

func (f *hostAccessibilityTestEngine) queryElements(ctx context.Context, _ DesktopElementQuery, _ *v1.DesktopWindow, _ []v1.DesktopWindow, _ v1.DesktopDisplay, _, _ int) (DesktopAccessibilityResult, error) {
	if f.queryStarted != nil {
		close(f.queryStarted)
		select {
		case <-ctx.Done():
			return DesktopAccessibilityResult{}, ctx.Err()
		case <-f.queryContinue:
		}
	}
	return DesktopAccessibilityResult{Info: f.info(), WindowID: "opaque-window", Elements: []DesktopResolvedElement{{Element: v1.DesktopUIElement{Ref: "e1", Role: DesktopRoleButton, Name: "Run", Enabled: true, Bounds: v1.DesktopRect{X: 40, Y: 80, Width: 80, Height: 40}, FrameBounds: &v1.DesktopRect{X: 20, Y: 40, Width: 40, Height: 20}}, NativeHandle: 123, WindowHandle: 456}}}, nil
}

func (f *hostAccessibilityTestEngine) performElementAction(_ context.Context, _ DesktopResolvedElement, action v1.DesktopAction) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.elementCalls++
	f.lastAction = action
	return "accessibility", f.elementErr
}

func (f *hostAccessibilityTestEngine) performBackgroundAction(_ context.Context, _ uintptr, _ *DesktopResolvedElement, action v1.DesktopAction, _ v1.DesktopDisplay, _, _ int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.backgroundCalls++
	f.lastAction = action
	return f.backgroundErr
}
func (*hostAccessibilityTestEngine) close() error { return nil }

func newHostAccessibilityTestDesktop(t *testing.T, engine *hostAccessibilityTestEngine) (*HostDesktop, *hostTestDriver) {
	t.Helper()
	physical := &hostTestDriver{}
	d, err := newHostDesktop(context.Background(), HostDesktopOptions{}, &hostAccessibilityTestDriver{hostTestDriver: physical, semantic: engine})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	})
	return d, physical
}

func TestHostDesktopAccessibilityRouting(t *testing.T) {
	for _, tc := range []struct {
		name, kind, mode, ref, method         string
		elementErr, backgroundErr, wantErr    error
		elementCalls, backgroundCalls, inputs int
	}{
		{"auto semantic", "invoke", "", "e1", "accessibility", nil, nil, nil, 1, 0, 0},
		{"explicit auto", "click", "auto", "e1", "accessibility", nil, nil, nil, 1, 0, 0},
		{"accessibility only", "invoke", "accessibility", "e1", "accessibility", ErrDesktopActionUnsupported, nil, ErrDesktopActionUnsupported, 1, 0, 0},
		{"background only", "click", "background", "e1", "background", nil, nil, nil, 0, 1, 0},
		{"window background", "click", "background", "", "background", nil, nil, nil, 0, 1, 0},
		{"explicit input", "click", "input", "e1", "input", nil, nil, nil, 0, 0, 1},
		{"legacy coordinate", "click", "", "", "input", nil, nil, nil, 0, 0, 1},
		{"legacy window", "focus_window", "", "", "window", nil, nil, nil, 0, 0, 1},
		{"invoke background fallback", "invoke", "auto", "e1", "background", ErrDesktopActionUnsupported, nil, nil, 1, 1, 0},
		{"value background fallback", "set_value", "", "e1", "background", ErrDesktopActionUnsupported, nil, nil, 1, 1, 0},
		{"semantic never physical", "toggle", "auto", "e1", "accessibility", ErrDesktopActionUnsupported, nil, ErrDesktopActionUnsupported, 1, 0, 0},
		{"ref never physical", "click", "auto", "e1", "background", ErrDesktopActionUnsupported, ErrDesktopActionUnsupported, ErrDesktopActionUnsupported, 1, 1, 0},
		{"ref key fallback", "key", "", "e1", "background", ErrDesktopActionUnsupported, nil, nil, 1, 1, 0},
		{"stale never fallback", "click", "", "e1", "accessibility", ErrDesktopElementStale, nil, ErrDesktopElementStale, 1, 0, 0},
		{"missing ref", "invoke", "accessibility", "", "", nil, nil, ErrDesktopActionUnsupported, 0, 0, 0},
		{"semantic needs ref", "invoke", "", "", "", nil, nil, ErrDesktopActionUnsupported, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := &hostAccessibilityTestEngine{elementErr: tc.elementErr, backgroundErr: tc.backgroundErr}
			d, physical := newHostAccessibilityTestDesktop(t, engine)
			if _, err := d.SnapshotWithQuery(context.Background(), DesktopElementQuery{IncludeTree: true}); err != nil {
				t.Fatal(err)
			}
			result, err := d.ExecuteAction(context.Background(), v1.DesktopAction{Kind: tc.kind, Ref: tc.ref, Mode: tc.mode})
			if !errors.Is(err, tc.wantErr) || result.Method != tc.method {
				t.Fatalf("result %+v, error %v; want %s, %v", result, err, tc.method, tc.wantErr)
			}
			if engine.elementCalls != tc.elementCalls || engine.backgroundCalls != tc.backgroundCalls || int(physical.injections.Load()) != tc.inputs {
				t.Fatalf("routes: element=%d background=%d input=%d", engine.elementCalls, engine.backgroundCalls, physical.injections.Load())
			}
			if tc.mode == "input" && (engine.lastAction.CoordSpace != "screen" || engine.lastAction.X != 80 || engine.lastAction.Y != 100) {
				t.Fatalf("input did not target element physical center: %+v", engine.lastAction)
			}
		})
	}
}

func TestHostDesktopQueuedElementCannotCrossNewQuery(t *testing.T) {
	engine := &hostAccessibilityTestEngine{}
	d, physical := newHostAccessibilityTestDesktop(t, engine)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := d.SnapshotWithQuery(ctx, DesktopElementQuery{IncludeTree: true}); err != nil {
		t.Fatal(err)
	}
	<-d.gate
	queued := &hostQueueContext{Context: ctx, entered: make(chan struct{})}
	done := make(chan error, 1)
	go func() { _, err := d.ExecuteAction(queued, v1.DesktopAction{Kind: "invoke", Ref: "e1"}); done <- err }()
	<-queued.entered
	if _, err := d.SnapshotWithQuery(ctx, DesktopElementQuery{IncludeTree: true}); err != nil {
		t.Fatal(err)
	}
	d.gate <- struct{}{}
	if err := <-done; !errors.Is(err, ErrDesktopElementStale) {
		t.Fatalf("queued ref: %v", err)
	}
	if engine.elementCalls != 0 || engine.backgroundCalls != 0 || physical.injections.Load() != 0 {
		t.Fatal("queued action used a new query's ref")
	}
}

func TestHostDesktopElementDragEndpoint(t *testing.T) {
	engine := &hostAccessibilityTestEngine{}
	d, _ := newHostAccessibilityTestDesktop(t, engine)
	s, err := d.SnapshotWithQuery(t.Context(), DesktopElementQuery{IncludeTree: true})
	if err != nil {
		t.Fatal(err)
	}
	drag := v1.DesktopAction{Kind: "drag", Ref: s.Elements[0].Ref, Mode: "input", CoordSpace: "normalized", EndX: 1, EndY: 1}
	if _, err := d.ExecuteAction(t.Context(), drag); err != nil {
		t.Fatal(err)
	}
	if got := engine.lastAction; got.CoordSpace != "screen" || got.X != 80 || got.Y != 100 || got.EndX != 2559 || got.EndY != 1439 {
		t.Fatalf("element drag changed coordinate space without converting the endpoint: %+v", got)
	}
}

func TestHostDesktopAccessibilityUnavailable(t *testing.T) {
	d := newHostTestDesktop(t, &hostTestDriver{})
	snapshot, err := d.Snapshot(context.Background())
	if err != nil || snapshot.Accessibility == nil || snapshot.Accessibility.Supported {
		t.Fatalf("unsupported capability %+v: %v", snapshot.Accessibility, err)
	}
	if _, err := d.SnapshotWithQuery(context.Background(), DesktopElementQuery{IncludeTree: true}); !errors.Is(err, ErrDesktopAccessibilityUnavailable) {
		t.Fatal(err)
	}
	if _, err := d.ExecuteAction(context.Background(), v1.DesktopAction{Kind: "click", Mode: "background"}); !errors.Is(err, ErrDesktopAccessibilityUnavailable) {
		t.Fatal(err)
	}
}

func TestHostDesktopElementInvalidation(t *testing.T) {
	for _, transition := range []string{"epoch", "display", "frame", "lock", "new query"} {
		t.Run(transition, func(t *testing.T) {
			d, _ := newHostAccessibilityTestDesktop(t, &hostAccessibilityTestEngine{})
			ctx := context.Background()
			if _, err := d.SnapshotWithQuery(ctx, DesktopElementQuery{IncludeTree: true}); err != nil {
				t.Fatal(err)
			}
			switch transition {
			case "epoch":
				for _, owner := range []string{"manual", "agent"} {
					if err := d.SetControlOwner(owner); err != nil {
						t.Fatal(err)
					}
				}
			case "display":
				if _, err := d.ExecuteAction(ctx, v1.DesktopAction{Kind: "select_display", DisplayID: "display-2"}); err != nil {
					t.Fatal(err)
				}
			case "frame":
				d.ownerMu.Lock()
				d.updateDesktopFrameSize(900, 500)
				d.ownerMu.Unlock()
			case "lock":
				d.setDesktopLocked(true)
				d.setDesktopLocked(false)
			case "new query":
				d.ownerMu.Lock()
				d.elements["old"] = d.elements["e1"]
				d.ownerMu.Unlock()
				if _, err := d.SnapshotWithQuery(ctx, DesktopElementQuery{IncludeTree: true}); err != nil {
					t.Fatal(err)
				}
				if _, err := d.resolveDesktopElement("old"); !errors.Is(err, ErrDesktopElementNotFound) {
					t.Fatal(err)
				}
				if _, err := d.ExecuteAction(ctx, v1.DesktopAction{Kind: "invoke", Ref: "e1"}); !errors.Is(err, ErrDesktopElementStale) {
					t.Fatalf("new query accepted its previous ref: %v", err)
				}
				return
			}
			if _, err := d.Snapshot(ctx); err != nil {
				t.Fatal(err)
			}
			if len(d.CachedState().Elements) != 0 {
				t.Fatal("invalidated elements remained cached")
			}
			if _, err := d.ExecuteAction(ctx, v1.DesktopAction{Kind: "invoke", Ref: "e1"}); !errors.Is(err, ErrDesktopElementStale) {
				t.Fatalf("stale ref: %v", err)
			}
		})
	}
}

func TestHostDesktopQueryFence(t *testing.T) {
	engine := &hostAccessibilityTestEngine{queryStarted: make(chan struct{}), queryContinue: make(chan struct{})}
	d, _ := newHostAccessibilityTestDesktop(t, engine)
	done := make(chan error, 1)
	go func() {
		_, err := d.SnapshotWithQuery(context.Background(), DesktopElementQuery{IncludeTree: true})
		done <- err
	}()
	<-engine.queryStarted
	for _, owner := range []string{"manual", "agent"} {
		if err := d.SetControlOwner(owner); err != nil {
			t.Fatal(err)
		}
	}
	close(engine.queryContinue)
	if err := <-done; !errors.Is(err, ErrDesktopElementStale) {
		t.Fatal(err)
	}
	if !d.CachedState().ObservationNeeded || len(d.CachedState().Elements) != 0 {
		t.Fatal("old query crossed observation fence")
	}
}

func TestHostDesktopElementGestureAndBounds(t *testing.T) {
	d, _ := newHostAccessibilityTestDesktop(t, &hostAccessibilityTestEngine{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gestures, _ := d.SubscribeEvents(ctx)
	snapshot, err := d.SnapshotWithQuery(ctx, DesktopElementQuery{IncludeTree: true})
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Elements[0].NormBounds == nil {
		t.Fatal("missing auto-populated NormBounds")
	}
	snapshot.Elements[0].FrameBounds.X = 999
	snapshot.Elements[0].NormBounds.X = 999
	ref := snapshot.Elements[0].Ref
	if _, err := d.ExecuteAction(ctx, v1.DesktopAction{Kind: "invoke", Ref: ref}); err != nil {
		t.Fatal(err)
	}
	gesture := <-gestures
	wantX, wantY := 40.0/2560.0, 80.0/1440.0
	wantW, wantH := 80.0/2560.0, 40.0/1440.0
	if gesture.CoordSpace != "normalized" || gesture.BBox == nil || gesture.Point == nil ||
		gesture.BBox.X != wantX || gesture.BBox.Y != wantY || gesture.BBox.Width != wantW || gesture.BBox.Height != wantH ||
		gesture.Point.X != wantX+wantW/2 || gesture.Point.Y != wantY+wantH/2 {
		t.Fatalf("gesture: %+v (bbox=%+v point=%+v)", gesture, gesture.BBox, gesture.Point)
	}
	d.ownerMu.Lock()
	target := d.elements[ref]
	target.Element.Bounds = v1.DesktopRect{}
	d.elements[ref] = target
	d.ownerMu.Unlock()
	if _, err := d.ExecuteAction(ctx, v1.DesktopAction{Kind: "click", Ref: ref, Mode: "input"}); !errors.Is(err, ErrDesktopActionUnsupported) {
		t.Fatal(err)
	}
}

func TestHostDesktopElementQueryValidation(t *testing.T) {
	for _, query := range []DesktopElementQuery{{MaxDepth: -1}, {MaxDepth: 13}, {MaxElements: -1}, {MaxElements: 301}, {Name: strings.Repeat("x", 1025)}, {Role: strings.Repeat("x", 65)}, {AutomationID: "bad\x00id"}} {
		if query.Validate() == nil {
			t.Fatalf("accepted %+v", query)
		}
	}
	for _, query := range []DesktopElementQuery{{IncludeTree: true}, {WindowID: "w"}, {WindowTitle: "t"}, {Role: "button"}, {Name: "n"}, {AutomationID: "a"}, {MaxDepth: 1}, {MaxElements: 1}} {
		if !query.WantsElements() || query.Validate() != nil {
			t.Fatalf("query %+v", query)
		}
	}
	if (DesktopElementQuery{}).WantsElements() {
		t.Fatal("empty query requests elements")
	}
	q := (DesktopElementQuery{}).WithDefaults()
	if q.MaxDepth != 6 || q.MaxElements != 120 {
		t.Fatal(q)
	}
	for _, action := range []v1.DesktopAction{{Kind: "click", Mode: "unknown"}, {Kind: "click", Ref: "bad/ref"}, {Kind: "click", Ref: strings.Repeat("e", 65)}} {
		if validateHostAction(action) == nil {
			t.Fatal("accepted invalid action")
		}
	}
}

func TestHostDesktopFrameBounds(t *testing.T) {
	display := hostTestDisplays()[1]
	got := desktopFrameBounds(v1.DesktopRect{X: -2600, Y: 40, Width: 140, Height: 80}, display, 1280, 720)
	want := &v1.DesktopRect{X: 0, Y: 20, Width: 50, Height: 40}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v want %+v", got, want)
	}
	if desktopFrameBounds(v1.DesktopRect{X: 20, Y: 20, Width: 10, Height: 10}, display, 1280, 720) != nil {
		t.Fatal("non-intersecting element")
	}
	norm := desktopNormBounds(v1.DesktopRect{X: -2600, Y: 144, Width: 356, Height: 288}, display)
	wantNorm := &v1.DesktopRect{X: 0, Y: 100, Width: 124, Height: 200}
	if !reflect.DeepEqual(norm, wantNorm) {
		t.Fatalf("norm bounds %+v want %+v", norm, wantNorm)
	}
	if desktopNormBounds(v1.DesktopRect{X: 20, Y: 20, Width: 10, Height: 10}, display) != nil {
		t.Fatal("non-intersecting norm bounds")
	}
}

func TestHostDesktopElementFiltersAndScroll(t *testing.T) {
	element := v1.DesktopUIElement{Role: DesktopRoleButton, Name: "Open 中文", AutomationID: "OpenID"}
	for _, tc := range []struct {
		query   DesktopElementQuery
		matches bool
	}{
		{DesktopElementQuery{Role: "BUTTON", Name: "open 中", AutomationID: "OpenID"}, true},
		{DesktopElementQuery{Role: DesktopRolePane}, false},
		{DesktopElementQuery{Name: "close"}, false},
		{DesktopElementQuery{AutomationID: "openid"}, false},
	} {
		if got := desktopElementMatches(tc.query, element); got != tc.matches {
			t.Fatalf("query %+v: %t", tc.query, got)
		}
	}
	for _, tc := range []struct {
		direction string
		dx, dy    int
	}{{"up", 0, -120}, {"down", 0, 120}, {"left", -120, 0}, {"right", 120, 0}, {"", 40, 80}} {
		action := v1.DesktopAction{Direction: tc.direction}
		if tc.direction == "" {
			action.DeltaX, action.DeltaY = 40, 80
		}
		if dx, dy := desktopScrollDeltas(action); dx != tc.dx || dy != tc.dy {
			t.Fatalf("scroll %s: %d,%d", tc.direction, dx, dy)
		}
	}
}
