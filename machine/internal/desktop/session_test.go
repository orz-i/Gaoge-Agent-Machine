package desktop_test

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/desktop"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/desktop/desktoptest"
)

type fixture struct {
	opts desktop.Options
	bind desktop.Binding
	done chan struct{}
	shot v1.DesktopScreenshotResult

	inspect func(context.Context, desktop.Target) (desktop.Binding, error)
	capture func(context.Context) (v1.DesktopScreenshotResult, error)
	query   func(context.Context, v1.DesktopElementQuery) (v1.DesktopSnapshot, error)
	execute func(context.Context, v1.DesktopStrictAction, desktop.Dispatch) (desktop.Receipt, error)
	stop    func(context.Context) error
	close   func() error

	queries, frames, batches, stops, closes atomic.Int32
}

func newFixture(t *testing.T, policy string) *fixture {
	t.Helper()
	profile := v1.DesktopProfile{
		Target: v1.DesktopTargetInteractive, InputPolicy: policy,
		Observations: []string{"screenshot", "windows", "tree"},
		Actions:      []v1.DesktopActionSpec{{Kind: "type"}, {Kind: "click", Button: "left", CoordSpace: "frame"}},
	}
	display := v1.DesktopDisplay{ID: "display-1", Width: 320, Height: 200, ScaleFactor: 1.25}
	request := v1.DesktopStrictCreate{DisplayID: display.ID}
	offer := v1.DesktopDiscovery{Desktops: []v1.DesktopSession{}, Displays: []v1.DesktopDisplay{display}}
	f := &fixture{done: make(chan struct{})}
	switch policy {
	case v1.DesktopPolicyIsolated:
		profile.Target, profile.AppID = v1.DesktopTargetManaged, "gam.fixture.editor"
		profile.Observations = []string{"screenshot"}
		request.DisplayID, request.Width, request.Height = "", display.Width, display.Height
		offer.Displays = nil
		f.bind.IsolationID = "Xvfb:7/worker-4"
	case v1.DesktopPolicyReadOnly:
		profile.Actions = []v1.DesktopActionSpec{}
	case v1.DesktopPolicyTargeted:
		profile.Actions = []v1.DesktopActionSpec{{Kind: "invoke", Mode: "accessibility"}, {Kind: "set_value", Mode: "accessibility"}}
	}
	offer.Capabilities, request.Require = []v1.DesktopProfile{profile}, profile
	f.bind.Bound = profile
	f.bind.Bound.Actions = slices.Clone(profile.Actions)
	f.bind.Bound.Observations = slices.Clone(profile.Observations)
	f.bind.Instance, f.bind.View, f.bind.MachineID, f.bind.Display = "instance-2", "focus-7", "machine", display
	f.opts = desktop.Options{
		Info:    v1.ComputerSession{ID: "session", Kind: "desktop", MachineID: f.bind.MachineID, ExpiresAt: time.Now().Add(time.Hour).Format(time.RFC3339)},
		Request: request, Discovery: offer, Reauthorize: func(ctx context.Context) error { return ctx.Err() },
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, display.Width, display.Height))); err != nil {
		t.Fatal(err)
	}
	f.shot = v1.DesktopScreenshotResult{PNG: buf.Bytes(), Width: display.Width, Height: display.Height, DisplayID: display.ID, ScaleFactor: display.ScaleFactor}
	return f
}

func (f *fixture) Binding(ctx context.Context, target desktop.Target) (desktop.Binding, error) {
	if f.inspect != nil {
		return f.inspect(ctx, target)
	}
	return f.bind, ctx.Err()
}

func (f *fixture) Screenshot(ctx context.Context) (v1.DesktopScreenshotResult, error) {
	f.frames.Add(1)
	if f.capture != nil {
		return f.capture(ctx)
	}
	return f.shot, ctx.Err()
}

func (f *fixture) Snapshot(ctx context.Context, q v1.DesktopElementQuery) (v1.DesktopSnapshot, error) {
	f.queries.Add(1)
	if f.query != nil {
		return f.query(ctx, q)
	}
	return f.tree(q), ctx.Err()
}

func (f *fixture) tree(q v1.DesktopElementQuery) v1.DesktopSnapshot {
	d := f.bind.Display
	snap := v1.DesktopSnapshot{
		DisplayID: d.ID, Width: d.Width, Height: d.Height, Displays: []v1.DesktopDisplay{d},
		Windows: []v1.DesktopWindow{{ID: "w", DisplayID: d.ID, PID: 25, Title: "editor"}},
	}
	if q.IncludeTree {
		snap.ElementsWindowID = q.WindowID
		snap.Elements = []v1.DesktopUIElement{{WindowID: "w", Enabled: true, Ref: "e", Actions: []string{"invoke"}}}
	}
	return snap
}

func (f *fixture) send() error { f.batches.Add(1); return nil }

func (f *fixture) Execute(ctx context.Context, a v1.DesktopStrictAction, dispatch desktop.Dispatch) (desktop.Receipt, error) {
	if f.execute != nil {
		return f.execute(ctx, a, dispatch)
	}
	return desktop.Receipt{}, dispatch(f.send)
}

func (f *fixture) Stop(ctx context.Context) error {
	f.stops.Add(1)
	if f.stop != nil {
		return f.stop(ctx)
	}
	return ctx.Err()
}

func (f *fixture) Done() <-chan struct{} { return f.done }

func (f *fixture) Close() error {
	f.closes.Add(1)
	if f.close != nil {
		return f.close()
	}
	return nil
}

func (f *fixture) open(t *testing.T) (*desktop.Session, v1.DesktopSession) {
	t.Helper()
	s, created, err := desktop.New(t.Context(), f.opts, f)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
		if f.closes.Load() != 1 {
			t.Errorf("driver closed %d times", f.closes.Load())
		}
	})
	return s, created
}

func observe(t *testing.T, s *desktop.Session, created v1.DesktopSession) v1.DesktopStrictAction {
	t.Helper()
	frame, err := s.Screenshot(t.Context(), created.Control.Token, v1.DesktopScreenshotOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return v1.DesktopStrictAction{
		Kind: "type", Text: new("abc"), ControlToken: created.Control.Token,
		ExpectedEpoch: created.ControlEpoch, ObservationID: frame.ObservationID,
	}
}

func TestAdapterContract(t *testing.T) {
	for _, policy := range []string{"shared", "targeted", "read_only", "isolated"} {
		t.Run(policy, func(t *testing.T) {
			f := newFixture(t, policy)
			s, created := f.open(t)
			sample := desktoptest.Sample{WindowID: "w", Action: v1.DesktopStrictAction{Kind: "type", Text: new("")}}
			if policy == "targeted" {
				sample.Action = v1.DesktopStrictAction{Kind: "invoke", Mode: "accessibility"}
			}
			desktoptest.Run(t, s, created, sample)
			if policy == "read_only" {
				if f.batches.Load() != 0 || f.stops.Load() != 0 || created.Control.Token != "" || created.Control.Mode != policy {
					t.Fatal("read-only driver entered the write path")
				}
			} else if f.batches.Load() != 2 || f.stops.Load() != 3 {
				t.Fatalf("dispatches=%d stops=%d", f.batches.Load(), f.stops.Load())
			}
		})
	}
}

func TestInterruptedAdapterContract(t *testing.T) {
	for _, policy := range []string{"isolated", "shared"} {
		t.Run(policy, func(t *testing.T) {
			f := newFixture(t, policy)
			if policy == "shared" {
				f.host()
			}
			f.execute = func(_ context.Context, _ v1.DesktopStrictAction, dispatch desktop.Dispatch) (desktop.Receipt, error) {
				for range 3 {
					if err := dispatch(f.send); err != nil {
						return desktop.Receipt{}, err
					}
				}
				return desktop.Receipt{}, nil
			}
			desktoptest.RunInterrupted(t, f.opts, f, desktoptest.Sample{Action: v1.DesktopStrictAction{Kind: "type", Text: new("abc")}})
			if f.batches.Load() != 1 || f.stops.Load() != 1 {
				t.Fatalf("sends=%d stops=%d", f.batches.Load(), f.stops.Load())
			}
		})
	}
}

func TestRejectsInconsistentActualBindingAndPreservesCloseError(t *testing.T) {
	for name, mutate := range map[string]func(*fixture){
		"machine":  func(f *fixture) { f.bind.MachineID = "other" },
		"instance": func(f *fixture) { f.bind.Instance = "" },
		"source":   func(f *fixture) { f.bind.View = "" },
		"display":  func(f *fixture) { f.bind.Display.ID = "other" },
		"scale":    func(f *fixture) { f.bind.Display.ScaleFactor = 2 },
		"wider binding": func(f *fixture) {
			f.bind.Bound.Actions = append(f.bind.Bound.Actions, v1.DesktopActionSpec{Kind: "key", Key: "a"})
		},
		"no policy":     func(f *fixture) { f.opts.Reauthorize = nil },
		"no lifetime":   func(f *fixture) { f.done = nil },
		"missing gate":  func(f *fixture) { f.opts.Lease = new(control.Lease) },
		"busy gate":     func(f *fixture) { f.host(); <-f.opts.Gate },
		"missing lease": func(f *fixture) { f.host(); f.opts.Lease = nil },
		"closed":        func(f *fixture) { close(f.done) },
		"expired":       func(f *fixture) { f.opts.Info.ExpiresAt = time.Now().Add(-time.Minute).Format(time.RFC3339) },
		"no isolation":  func(f *fixture) { f.bind.IsolationID = "" },
		"read lease":    func(f *fixture) { f.host() },
	} {
		t.Run(name, func(t *testing.T) {
			policy := "shared"
			switch name {
			case "no isolation":
				policy = "isolated"
			case "read lease":
				policy = "read_only"
			}
			f := newFixture(t, policy)
			mutate(f)
			cleanup := errors.New("cleanup")
			f.close = func() error { return cleanup }
			s, state, err := desktop.New(t.Context(), f.opts, f)
			var rollback *desktop.CleanupError
			if s != nil || state.Control.Token != "" || !errors.As(err, &rollback) || !errors.Is(rollback, cleanup) || !errors.Is(err, desktop.ErrOutcomeUnknown) || f.closes.Load() != 1 {
				t.Fatalf("invalid open, err=%v closes=%d", err, f.closes.Load())
			}
		})
	}
}

func (f *fixture) host() {
	f.opts.Lease, f.opts.Gate = new(control.Lease), make(chan struct{}, 1)
	f.opts.Gate <- struct{}{}
}
