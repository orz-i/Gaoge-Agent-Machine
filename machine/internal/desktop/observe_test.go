package desktop_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/desktop"
)

func TestReadOnlyScopeAndExplicitWindow(t *testing.T) {
	type key struct{}
	f := newFixture(t, "read_only")
	f.opts.Request.Require.Observations = []string{"windows", "tree"}
	f.bind.Bound.Observations = []string{"windows", "tree"}
	failure := errors.New("tree permission denied")
	f.query = func(op context.Context, q v1.DesktopElementQuery) (v1.DesktopSnapshot, error) {
		if op.Value(key{}) != q.WindowID {
			t.Error("read inherited another request's values")
		}
		if q.IncludeTree {
			return v1.DesktopSnapshot{}, failure
		}
		return f.tree(q), nil
	}
	s, _ := f.open(t)
	ctx := context.WithValue(t.Context(), key{}, "")
	window := v1.DesktopElementQuery{WindowID: "w", IncludeTree: true}
	for _, q := range []v1.DesktopElementQuery{window, {WindowTitle: "editor"}, {IncludeTree: true}} {
		if _, err := s.Snapshot(ctx, "", q); err == nil {
			t.Fatal("accepted unlisted or implicit tree target")
		}
	}
	if _, err := s.Snapshot(ctx, "agent", v1.DesktopElementQuery{}); !errors.Is(err, control.ErrControlDenied) || f.queries.Load() != 0 {
		t.Fatalf("accepted token on read-only request: %v", err)
	}
	list, err := s.Snapshot(ctx, "", v1.DesktopElementQuery{})
	if err != nil || !s.Current(list.ObservationID) {
		t.Fatalf("listing: %v", err)
	}
	if _, err := s.Snapshot(context.WithValue(ctx, key{}, "w"), "", window); !errors.Is(err, failure) || s.Current(list.ObservationID) {
		t.Fatalf("tree error or stale listing: %v", err)
	}
	if _, err := s.Screenshot(ctx, "", v1.DesktopScreenshotOptions{}); !errors.Is(err, v1.ErrCapabilityUnavailable) || f.frames.Load() != 0 {
		t.Fatalf("screenshot outside binding: %v", err)
	}
}

func TestSnapshotRedactsProtectedValuesAcrossPolicies(t *testing.T) {
	for _, policy := range []string{"read_only", "targeted", "shared"} {
		t.Run(policy, func(t *testing.T) {
			f := newFixture(t, policy)
			q := v1.DesktopElementQuery{WindowID: "w", IncludeTree: true}
			raw := f.tree(q)
			raw.Elements[0].Value = "public"
			raw.Elements = append(raw.Elements, v1.DesktopUIElement{WindowID: "w", Ref: "field", ParentRef: "e", Password: true, Value: "sensitive"})
			f.query = func(_ context.Context, query v1.DesktopElementQuery) (v1.DesktopSnapshot, error) {
				if query.IncludeTree {
					return raw, nil
				}
				return f.tree(query), nil
			}
			s, info := f.open(t)
			if _, err := s.Snapshot(t.Context(), info.Control.Token, v1.DesktopElementQuery{}); err != nil {
				t.Fatal(err)
			}
			snapshot, err := s.Snapshot(t.Context(), info.Control.Token, q)
			if err != nil || len(snapshot.Elements) != 2 {
				t.Fatalf("missing tree: %v", err)
			}
			parent, field := snapshot.Elements[0], snapshot.Elements[1]
			if parent.Value != "public" || !field.Password || field.Value != "" || field.ParentRef != parent.Ref || raw.Elements[1].Value != "sensitive" {
				t.Fatal("redaction exposed a password, broke the tree or modified driver data")
			}
		})
	}
}

func TestCheckObservationUsesCapturedTargetAndCurrentLease(t *testing.T) {
	for _, policy := range []string{"targeted", "read_only"} {
		for _, change := range []string{"window", "focus", "invalidate"} {
			t.Run(policy+"/"+change, func(t *testing.T) {
				f := newFixture(t, policy)
				var changed atomic.Bool
				var s *desktop.Session
				f.inspect = func(_ context.Context, target desktop.Target) (desktop.Binding, error) {
					b := f.bind
					if changed.Load() && target.WindowID == "w" {
						switch change {
						case "window":
							return b, v1.ErrElementStale
						case "focus":
							b.View = "different focus"
						case "invalidate":
							s.Invalidate(control.ErrStaleObservation)
						}
					}
					return b, nil
				}
				s, created := f.open(t)
				list, err := s.Snapshot(t.Context(), created.Control.Token, v1.DesktopElementQuery{})
				if err != nil {
					t.Fatal(err)
				}
				q := v1.DesktopElementQuery{WindowID: "w", IncludeTree: true}
				tree, err := s.Snapshot(t.Context(), created.Control.Token, q)
				if err != nil {
					t.Fatal(err)
				}
				if err := s.CheckObservation(t.Context(), list.ObservationID); !errors.Is(err, control.ErrStaleObservation) {
					t.Fatalf("superseded list: %v", err)
				}
				if err := s.CheckObservation(t.Context(), tree.ObservationID); err != nil {
					t.Fatal(err)
				}
				changed.Store(true)
				want := v1.ErrElementStale
				if change == "invalidate" {
					want = control.ErrStaleObservation
				}
				if err := s.CheckObservation(t.Context(), tree.ObservationID); !errors.Is(err, want) || s.Current(tree.ObservationID) {
					t.Fatalf("expired tree could be written: %v", err)
				}
			})
		}
	}
}

func TestCanceledAndInvalidatedReadOnlyCapture(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, "read_only")
		finish := make(chan struct{})
		f.capture = func(op context.Context) (v1.DesktopScreenshotResult, error) {
			<-finish
			return f.shot, nil
		}
		s, _ := f.open(t)
		read := func(ctx context.Context) <-chan error {
			out := make(chan error, 1)
			go func() {
				r, err := s.Screenshot(ctx, "", v1.DesktopScreenshotOptions{})
				if err != nil && (r.PNG != nil || r.ObservationID != "") {
					t.Error("published stale pixels")
				}
				out <- err
			}()
			synctest.Wait()
			return out
		}
		active := read(t.Context())
		ctx, cancel := context.WithCancel(t.Context())
		queued := read(ctx)
		cancel()
		if err := <-queued; !errors.Is(err, context.Canceled) || f.frames.Load() != 1 {
			t.Fatalf("queued read: %v", err)
		}
		s.Invalidate(desktop.ErrLocked)
		close(finish)
		if err := <-active; err == nil || !s.Info().DesktopLocked {
			t.Fatalf("accepted in-flight frame across lock: %v", err)
		}
		if err := <-read(t.Context()); err != nil || s.Info().DesktopLocked {
			t.Fatalf("fresh observation could not recover: %v", err)
		}
	})
}

func TestCorruptOrMismatchedCapturesCannotAcknowledge(t *testing.T) {
	for name, adjust := range map[string]func(*v1.DesktopScreenshotResult){
		"wrong scale": func(r *v1.DesktopScreenshotResult) { r.ScaleFactor++ },
		"crop":        func(r *v1.DesktopScreenshotResult) { r.Region = new(v1.DesktopRect) },
		"other":       func(r *v1.DesktopScreenshotResult) { r.DisplayID = "other" },
		"truncated":   func(r *v1.DesktopScreenshotResult) { r.PNG = r.PNG[:len(r.PNG)-5] },
		"trailing":    func(r *v1.DesktopScreenshotResult) { r.PNG = append(r.PNG, 1) },
		"bad header":  func(r *v1.DesktopScreenshotResult) { r.PNG = []byte("PNG") },
		"driver ID":   func(r *v1.DesktopScreenshotResult) { r.ObservationID = "forged" },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, "shared")
			f.capture = func(context.Context) (v1.DesktopScreenshotResult, error) {
				r := f.shot
				if f.frames.Load() > 1 {
					adjust(&r)
				}
				return r, nil
			}
			s, created := f.open(t)
			a := observe(t, s, created)
			r, err := s.Screenshot(t.Context(), created.Control.Token, v1.DesktopScreenshotOptions{})
			if err == nil || len(r.PNG) > 0 || !s.Info().ObservationNeeded || s.Current(a.ObservationID) {
				t.Fatalf("invalid frame escaped: %v", err)
			}
		})
	}
}

func TestTargetedRequiresCurrentListedWindowAndExactReference(t *testing.T) {
	for _, scenario := range []string{"wrong window", "stale ref", "different action", "replaced process", "replaced target", "unowned popup", "cross-window tree", "duplicate window", "wrong screen", "handoff"} {
		t.Run(scenario, func(t *testing.T) {
			f := newFixture(t, "targeted")
			var replaced atomic.Bool
			f.inspect = func(ctx context.Context, target desktop.Target) (desktop.Binding, error) {
				b := f.bind
				if replaced.Load() {
					b.View = "same title, new native window"
				}
				if target.Ref == "e" && scenario == "unowned popup" {
					return desktop.Binding{}, v1.ErrElementStale
				}
				return b, ctx.Err()
			}
			f.query = func(ctx context.Context, q v1.DesktopElementQuery) (v1.DesktopSnapshot, error) {
				r := f.tree(q)
				if q.IncludeTree {
					switch scenario {
					case "replaced process":
						r.Windows[0].PID++
					case "cross-window tree":
						r.Elements[0].WindowID = "other"
					case "duplicate window":
						r.Windows = append(r.Windows, r.Windows[0])
					case "wrong screen":
						r.Windows[0].DisplayID = "other"
					}
				}
				return r, ctx.Err()
			}
			s, created := f.open(t)
			token := created.Control.Token
			if _, err := s.Snapshot(t.Context(), token, v1.DesktopElementQuery{}); err != nil {
				t.Fatal(err)
			}
			if scenario == "handoff" {
				grant, err := s.Control(t.Context(), v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1}, true)
				if err != nil {
					t.Fatal(err)
				}
				token = grant.Token
			}
			tree, err := s.Snapshot(t.Context(), token, v1.DesktopElementQuery{IncludeTree: true, WindowID: "w"})
			switch scenario {
			case "handoff", "duplicate window", "wrong screen", "cross-window tree", "replaced process":
				if !errors.Is(err, v1.ErrElementStale) || tree.Elements != nil {
					t.Fatalf("published stale tree: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			a := v1.DesktopStrictAction{Kind: "invoke", Mode: "accessibility", WindowID: "w", Ref: tree.Elements[0].Ref, ObservationID: tree.ObservationID, ExpectedEpoch: 1, ControlToken: token}
			want := v1.ErrElementStale
			switch scenario {
			case "wrong window":
				a.WindowID = "other"
			case "stale ref":
				next, err := s.Snapshot(t.Context(), token, v1.DesktopElementQuery{IncludeTree: true, WindowID: "w"})
				if err != nil || next.Elements[0].Ref == a.Ref {
					t.Fatalf("reused reference: %v", err)
				}
				if _, err := s.Action(t.Context(), a); !errors.Is(err, v1.ErrElementStale) || !s.Current(next.ObservationID) {
					t.Fatalf("old tree changed the current observation: %v", err)
				}
				a.ObservationID = next.ObservationID
			case "different action":
				a.Kind, a.Text, want = "set_value", new(""), v1.ErrCapabilityUnavailable
				tree.Elements[0].Actions[0] = "set_value"
			case "replaced target":
				replaced.Store(true)
			}
			if _, err := s.Action(t.Context(), a); !errors.Is(err, want) || !errors.Is(err, desktop.ErrNotDelivered) || f.batches.Load() != 0 {
				t.Fatalf("unexpected element receipt: %v", err)
			}
		})
	}
}

func TestBindingLossDuringCaptureAndWhileIdle(t *testing.T) {
	for _, scenario := range []string{"lock", "focus", "resize", "display", "replacement", "isolation", "expired policy", "driver exit", "idle revocation", "idle binding", "lifetime"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t, "isolated")
				var changed atomic.Bool
				f.inspect = func(ctx context.Context, _ desktop.Target) (desktop.Binding, error) {
					b := f.bind
					if changed.Load() {
						switch scenario {
						case "lock":
							return desktop.Binding{}, desktop.ErrLocked
						case "focus":
							b.View = "different"
						case "resize":
							b.Display.Width++
						case "display":
							b.Display.ID = "fallback"
						case "replacement", "idle binding":
							b.Instance = "new"
						case "isolation":
							b.IsolationID = ""
						}
					}
					return b, ctx.Err()
				}
				f.opts.Reauthorize = func(ctx context.Context) error {
					if changed.Load() && (scenario == "expired policy" || scenario == "idle revocation") {
						return errors.New("authorization expired")
					}
					return ctx.Err()
				}
				f.capture = func(context.Context) (v1.DesktopScreenshotResult, error) {
					changed.Store(f.frames.Load() > 1)
					return f.shot, nil
				}
				if scenario == "lifetime" {
					f.opts.Info.ExpiresAt = time.Now().Add(time.Second).Format(time.RFC3339)
				}
				s, created := f.open(t)
				a := observe(t, s, created)
				switch scenario {
				case "idle revocation", "idle binding", "lifetime":
					changed.Store(true)
					time.Sleep(2 * time.Second)
				case "driver exit":
					close(f.done)
				default:
					frame, err := s.Screenshot(t.Context(), created.Control.Token, v1.DesktopScreenshotOptions{})
					if err == nil || frame.PNG != nil || s.Current(a.ObservationID) {
						t.Fatalf("stale capture escaped: %v", err)
					}
				}
				synctest.Wait()
				if scenario == "lock" || scenario == "focus" {
					changed.Store(false)
					if _, err := s.Action(t.Context(), a); !errors.Is(err, control.ErrStaleObservation) || f.batches.Load() != 0 {
						t.Fatalf("revived old observation: %v", err)
					}
					return
				}
				if f.closes.Load() != 1 || s.Current(a.ObservationID) {
					t.Fatalf("driver not reclaimed: closes=%d", f.closes.Load())
				}
				want := desktop.ErrEvidenceLost
				if scenario == "lifetime" {
					want = context.DeadlineExceeded
				}
				if !errors.Is(s.Cause(), want) {
					t.Fatalf("termination cause = %v, want %v", s.Cause(), want)
				}
			})
		})
	}
}
