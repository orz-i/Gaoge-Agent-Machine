package hostdesktop

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/desktop"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/desktop/desktoptest"
)

// The only I/O here is the synthetic PNG encoder. Even discovery and override
// startup are injected so the tests never consult a running desktop.
type hostFixture struct {
	*hostTestDriver
	hit func() string

	platform                                           strictPlatform
	engine                                             fixtureTree
	state                                              sync.Mutex
	status                                             strictStatus
	needs                                              []strictNeeds
	items                                              []v1.DesktopWindow
	started                                            int64
	focus                                              string
	fault                                              error
	blocked                                            bool
	inputs                                             []v1.DesktopAction
	onCheck                                            func(context.Context, int32)
	after                                              func(context.Context)
	host                                               *HostDesktop
	listenErr, stopErr, closeErr                       error
	listening, denied                                  atomic.Bool
	opens, starts, closes, trees, reads, sends, checks atomic.Int32
}

type fixtureTree struct {
	unsupportedDesktopAccessibility
	owner                    *hostFixture
	stale, readonly, foreign atomic.Bool
}

func newHostFixture() *hostFixture {
	selected := v1.DesktopDisplay{ID: "display-2", X: -320, Y: -33, Width: 320, Height: 200, DPI: 144, ScaleFactor: 2}
	other := v1.DesktopDisplay{ID: "display-1", Primary: true, Width: 1920, Height: 1080, DPI: 96, ScaleFactor: 1}
	f := &hostFixture{
		hostTestDriver: &hostTestDriver{realPNG: true, dynamicFrameSize: true},
		status:         strictStatus{strictNeeds: strictNeeds{screenshot: true, windows: true, tree: true, shared: true}, displays: []v1.DesktopDisplay{other, selected}, instance: "login-7"},
		items: []v1.DesktopWindow{
			{ID: "window-1", PID: 21, DisplayID: other.ID, Bounds: v1.DesktopRect{Width: 120, Height: 90}},
			{ID: "window-2", PID: 22, DisplayID: selected.ID, Active: true, Bounds: v1.DesktopRect{X: -320, Y: -33, Width: 300, Height: 160}},
		},
		started: 11,
		focus:   "editor-1",
	}
	f.engine.owner = f
	f.platform = strictPlatform{inspect: f.inspect, open: func(strictNeeds) strictNative {
		f.opens.Add(1)
		return f
	}}
	return f
}

func (f *hostFixture) inspect(ctx context.Context, needs strictNeeds) (strictStatus, error) {
	f.state.Lock()
	defer f.state.Unlock()
	f.needs = append(f.needs, needs)
	s := f.status
	s.displays = slices.Clone(s.displays)
	return s, errors.Join(f.fault, ctx.Err())
}

func (f *hostFixture) windows([]v1.DesktopDisplay) (*v1.DesktopWindow, []v1.DesktopWindow, error) {
	f.state.Lock()
	defer f.state.Unlock()
	f.reads.Add(1)
	for _, w := range f.items {
		if w.Active {
			return &w, slices.Clone(f.items), nil
		}
	}
	return nil, slices.Clone(f.items), nil
}

func (f *hostFixture) startOverride(host *HostDesktop) error {
	f.starts.Add(1)
	f.host = host
	f.listening.Store(f.listenErr == nil)
	return f.listenErr
}

func (f *hostFixture) overrideReady() bool { return f.listening.Load() }

func (f *hostFixture) processStart(int) (int64, error) {
	f.state.Lock()
	defer f.state.Unlock()
	return f.started, nil
}

func (f *hostFixture) hitTarget(_ context.Context, w v1.DesktopWindow, x, y int) (string, error) {
	if w.PID != 22 || x != -320 || y != -33 {
		return "", control.ErrStaleObservation
	}
	if f.hit != nil {
		return f.hit(), nil
	}
	return "button", nil
}

func (f *hostFixture) inputFocus(ctx context.Context, d v1.DesktopDisplay, w v1.DesktopWindow, t desktop.Target) (string, error) {
	if t.Action.Kind != "" {
		n := f.checks.Add(1)
		if f.onCheck != nil {
			f.onCheck(ctx, n)
		}
	}
	f.state.Lock()
	defer f.state.Unlock()
	if f.blocked || w.PID != 22 || w.DisplayID != d.ID {
		return "", control.ErrStaleObservation
	}
	return f.focus, ctx.Err()
}

func (f *hostFixture) execute(ctx context.Context, a v1.DesktopAction, d v1.DesktopDisplay, width, height int, dispatch func(func() error) error) error {
	if a.Mode != "input" || d.ID != "display-2" || width != d.Width || height != d.Height || a.Ref != "" || a.WindowID != "" {
		return errors.New("unexpected native input")
	}
	err := dispatch(func() error {
		f.state.Lock()
		defer f.state.Unlock()
		f.inputs = append(f.inputs, a)
		f.injections.Add(1)
		return nil
	})
	if err == nil && f.after != nil {
		f.after(ctx)
	}
	return err
}

func (f *hostFixture) release() error {
	f.releases.Add(1)
	return f.stopErr
}

func (f *hostFixture) close() error {
	f.closes.Add(1)
	f.listening.Store(false)
	return f.closeErr
}

func (f *hostFixture) accessibility() hostDesktopAccessibilityDriver { return &f.engine }

func (*fixtureTree) info() v1.DesktopAccessibilityInfo {
	return v1.DesktopAccessibilityInfo{Supported: true, Engine: "fixture", BackgroundDispatch: true}
}

func (e *fixtureTree) strictTree(_ context.Context, w v1.DesktopWindow, d v1.DesktopDisplay, q v1.DesktopElementQuery) (DesktopAccessibilityResult, error) {
	e.owner.trees.Add(1)
	if q.WindowID != "window-2" || w.ID != q.WindowID || w.PID != 22 || w.DisplayID != d.ID {
		return DesktopAccessibilityResult{}, ErrDesktopElementStale
	}
	element := v1.DesktopUIElement{
		Ref: "e1", WindowID: w.ID, Enabled: true, ReadOnly: e.readonly.Load(), Actions: []string{"focus", "invoke", "set_value"},
		Bounds: v1.DesktopRect{X: -309, Y: -23, Width: 20, Height: 20},
	}
	if e.foreign.Load() {
		element.WindowID = "window-1"
	}
	secure := element
	secure.Ref, secure.Password, secure.Value = "e2", true, "secret"
	return DesktopAccessibilityResult{Info: e.info(), WindowID: w.ID, Elements: []DesktopResolvedElement{{Element: element, NativeHandle: 123}, {Element: secure}}}, nil
}

func (e *fixtureTree) strictElement(_ context.Context, w v1.DesktopWindow, node DesktopResolvedElement, a v1.DesktopAction, dispatch desktop.Dispatch) error {
	e.owner.checks.Add(1)
	if w.PID != 22 || node.NativeHandle != 123 || w.ID != a.WindowID || a.Mode != "accessibility" || e.stale.Load() || e.readonly.Load() && a.Kind == "set_value" {
		return ErrDesktopElementStale
	}
	if dispatch == nil {
		return nil
	}
	return dispatch(func() error {
		e.owner.sends.Add(1)
		return nil
	})
}

func (f *hostFixture) options(t *testing.T, policy string) desktop.Options {
	t.Helper()
	d, err := f.platform.discover(t.Context(), func(use string) bool { return use == policy })
	if err != nil || len(d.Capabilities) != 1 {
		t.Fatalf("discover %s: %+v, %v", policy, d, err)
	}
	return desktop.Options{
		Info:      v1.ComputerSession{ID: "fixture", Kind: "desktop", MachineID: "local", ExpiresAt: time.Now().Add(time.Hour).Format(time.RFC3339)},
		Discovery: d, Request: v1.DesktopStrictCreate{DisplayID: "display-2", Require: d.Capabilities[0]},
		Reauthorize: func(ctx context.Context) error {
			if f.denied.Load() {
				return control.ErrControlDenied
			}
			return ctx.Err()
		},
	}
}

func (f *hostFixture) start(t *testing.T, opts desktop.Options) (*desktop.Session, v1.DesktopSession) {
	t.Helper()
	s, created, err := f.platform.start(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := opts.Discovery.ValidateBound(opts.Request, created); err != nil {
		t.Fatal(err)
	}
	return s, created
}

func TestStrictHostContract(t *testing.T) {
	for _, tc := range []struct {
		policy string
		action v1.DesktopStrictAction
	}{
		{v1.DesktopPolicyReadOnly, v1.DesktopStrictAction{Kind: "type", Text: new("denied")}},
		{v1.DesktopPolicyTargeted, v1.DesktopStrictAction{Kind: "invoke", Mode: "accessibility"}},
		{v1.DesktopPolicyTargeted, v1.DesktopStrictAction{Kind: "set_value", Mode: "accessibility", Text: new("")}},
		{v1.DesktopPolicyShared, v1.DesktopStrictAction{Kind: "click", Button: "left", CoordSpace: "frame", X: new(0), Y: new(0)}},
		{v1.DesktopPolicyShared, v1.DesktopStrictAction{Kind: "key", Key: "enter"}},
		{v1.DesktopPolicyShared, v1.DesktopStrictAction{Kind: "type", Text: new(strings.Repeat("a汉😀", 9))}},
	} {
		t.Run(tc.policy+"_"+tc.action.Kind, func(t *testing.T) {
			f := newHostFixture()
			opts := f.options(t, tc.policy)
			s, created := f.start(t, opts)
			sample := desktoptest.Sample{Action: tc.action, WindowID: "window-2"}
			desktoptest.Run(t, s, created, sample)
			if f.opens.Load() != 1 || f.closes.Load() != 1 || f.listening.Load() {
				t.Fatal("resource ownership mismatch")
			}
			if tc.policy != v1.DesktopPolicyShared && (f.starts.Load()+f.injections.Load()+f.releases.Load() != 0) {
				t.Fatal("touched physical input in read-only or targeted session")
			}
			switch tc.policy {
			case v1.DesktopPolicyReadOnly:
				if created.Control.Token != "" || f.sends.Load() != 0 || f.trees.Load() != 1 {
					t.Fatal("read-only authority")
				}
				return
			case v1.DesktopPolicyTargeted:
				if f.sends.Load() != 2 || f.checks.Load() < 6 {
					t.Fatal("semantic mutations did not recheck the target")
				}
			case v1.DesktopPolicyShared:
				if f.starts.Load() != 1 || f.injections.Load() < 2 || f.checks.Load() < f.injections.Load()+2 {
					t.Fatal("missing takeover or batch verification")
				}
				if tc.action.Kind == "type" {
					var text strings.Builder
					for _, batch := range f.inputs {
						if len([]rune(batch.Text)) > 8 {
							t.Fatal("unbounded batch")
						}
						text.WriteString(batch.Text)
					}
					if text.String() != strings.Repeat(*tc.action.Text, 2) {
						t.Fatal("corrupt or repeated text")
					}
				}
			}
			interrupted := newHostFixture()
			opts = interrupted.options(t, tc.policy)
			a := interrupted.platform.prepare(t.Context(), &opts, opts.Discovery.Displays[1])
			if a.needs.shared {
				// RunInterrupted owns desktop.New so simulate a live passive
				// listener without attaching callbacks to an uninitialized lease.
				interrupted.listening.Store(true)
				a.active.Store(true)
			}
			if opts.Gate != a.host.gate || opts.Lease != &a.host.lease || opts.Notify == nil {
				t.Fatal("session does not reuse native gate and lease")
			}
			desktoptest.RunInterrupted(t, opts, a, sample)
		})
	}
}
