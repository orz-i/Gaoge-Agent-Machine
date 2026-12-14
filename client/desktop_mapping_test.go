package client

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func withDesktopScale(step desktopStep, value string) desktopStep {
	modify := step.modify
	step.modify = func(r *http.Response) {
		if modify != nil {
			modify(r)
		}
		r.Header.Set(v1.DesktopScaleFactorHeader, value)
	}
	return step
}

// The interactive offer deliberately reuses the private display ID. Only
// the session entries in these listings describe the private display.
func privateMappingSteps() (v1.DesktopStrictCreate, []desktopStep, func(...v1.DesktopDisplay) desktopStep) {
	req := strictRequest("isolated")
	req.Require.Observations = append(req.Require.Observations, "windows", "tree")
	s := strictSession(req)
	offer := strictOffer(strictRequest("read_only"))
	offer.Capabilities = append(offer.Capabilities, req.Require)
	opening := []desktopStep{
		{route: strictList, reply: offer},
		{route: strictOpen, body: req, status: http.StatusCreated, reply: s},
	}
	return req, opening, func(displays ...v1.DesktopDisplay) desktopStep {
		listed := s
		listed.Control.Token, listed.Displays = "", displays
		d := offer
		d.Desktops = []v1.DesktopSession{listed}
		return desktopStep{route: strictList, reply: d}
	}
}

func TestStrictRefreshLearnsPrivateMapping(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*v1.DesktopDisplay){
		"zero x":     func(d *v1.DesktopDisplay) { d.X = 200 },
		"negative y": func(d *v1.DesktopDisplay) { d.Y = 0 },
		"width":      func(d *v1.DesktopDisplay) { d.Width++ },
		"height":     func(d *v1.DesktopDisplay) { d.Height++ },
		"dpi":        func(d *v1.DesktopDisplay) { d.DPI = 120 },
		"scale":      func(d *v1.DesktopDisplay) { d.ScaleFactor = 2 },
	} {
		t.Run(name, func(t *testing.T) {
			req, steps, listing := privateMappingSteps()
			origin := v1.DesktopDisplay{ID: "d", Width: req.Width, Height: req.Height, Y: -200}
			other, dpi, scale, changed := origin, origin, origin, origin
			other.ID, other.X, other.ScaleFactor = "other", 300, 3
			dpi.DPI, scale.ScaleFactor = 96, 1.25
			change(&changed)
			c := desktopScript(t, append(steps,
				listing(other, origin), listing(dpi), listing(scale), listing(), listing(origin), listing(changed), listing(changed),
			)...)
			h, created, err := c.OpenStrictDesktop(t.Context(), "m", req)
			if err != nil || len(created.Displays) != 0 {
				t.Fatalf("expected creation without private mapping, got %+v, %v", created.Displays, err)
			}
			for range 5 {
				got, err := h.Refresh(t.Context())
				if err != nil || got.Control.Token != "" {
					t.Fatalf("consistent partial mapping rejected or token exposed: %v", err)
				}
				for i := range got.Displays {
					got.Displays[i] = changed
				}
			}
			for range 2 {
				if got, err := h.Refresh(t.Context()); err == nil || got.ID != "" {
					t.Fatalf("accepted private remapping: %+v", got.Displays)
				}
			}
		})
	}
}

func TestStrictFramePinsScaleWithoutInferringOrigin(t *testing.T) {
	t.Parallel()
	req, steps, listing := privateMappingSteps()
	origin := v1.DesktopDisplay{ID: "d", Width: req.Width, Height: req.Height, X: -320}
	changed := origin
	changed.ScaleFactor = 2
	bad := windowSnapshot("wrong", false)
	bad.Displays = []v1.DesktopDisplay{{ID: "d", Width: req.Width, Height: req.Height, X: -100, DPI: 96, ScaleFactor: 2}}
	c := desktopScript(t, append(steps,
		withDesktopScale(frameStep(t, "t1", "first"), "1.5"), frameStep(t, "t1", "o1"),
		withDesktopScale(frameStep(t, "t1", "changed"), "2"),
		desktopStep{route: strictSnapshot, token: "t1", reply: bad},
		listing(origin), listing(), listing(changed),
	)...)
	h, _, err := c.OpenStrictDesktop(t.Context(), "m", req)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []float64{1.5, 0} {
		if shot, err := h.Screenshot(t.Context(), "t1"); err != nil || shot.ScaleFactor != want {
			t.Fatalf("scale = %g, want %g, %v", shot.ScaleFactor, want, err)
		}
	}
	if shot, err := h.Screenshot(t.Context(), "t1"); err == nil || shot.PNG != nil || shot.ObservationID != "" {
		t.Fatal("published a remapped frame")
	}
	if _, err := h.Action(t.Context(), strictClick()); err == nil {
		t.Fatal("failed frame left previous observation usable")
	}
	if _, err := h.Snapshot(t.Context(), "t1", v1.DesktopElementQuery{}); err == nil {
		t.Fatal("snapshot replaced the first PNG scale")
	}
	for range 2 {
		if _, err := h.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.Refresh(t.Context()); err == nil {
		t.Fatal("listing replaced the first PNG scale")
	}
}

func TestStrictSnapshotCompletesPrivateMapping(t *testing.T) {
	t.Parallel()
	req, steps, listing := privateMappingSteps()
	list, tree := windowSnapshot("list", false), windowSnapshot("tree", true)
	display := v1.DesktopDisplay{ID: "d", Width: req.Width, Height: req.Height, X: 120, DPI: 96}
	tree.Displays = []v1.DesktopDisplay{display}
	changed := display
	changed.DPI = 144
	wrongOrigin := tree
	wrongOrigin.ObservationID = "moved"
	wrongOrigin.Displays = []v1.DesktopDisplay{{ID: "d", Width: req.Width, Height: req.Height}}
	c := desktopScript(t, append(steps,
		withDesktopScale(desktopStep{route: strictSnapshot, token: "t1", reply: list}, "1.25"),
		desktopStep{route: strictTree, token: "t1", reply: tree},
		desktopStep{route: strictTree, token: "t1", reply: wrongOrigin},
		withDesktopScale(frameStep(t, "t1", "frame"), "2"),
		listing(), listing(changed),
	)...)
	h, _, err := c.OpenStrictDesktop(t.Context(), "m", req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Snapshot(t.Context(), "t1", v1.DesktopElementQuery{}); err != nil {
		t.Fatal(err)
	}
	q := v1.DesktopElementQuery{WindowID: "w:1&x", IncludeTree: true}
	got, err := h.Snapshot(t.Context(), "t1", q)
	if err != nil {
		t.Fatal(err)
	}
	got.Displays[0] = changed
	if snap, err := h.Snapshot(t.Context(), "t1", q); err == nil || snap.ObservationID != "" || len(snap.Elements) != 0 {
		t.Fatal("published remapped tree")
	}
	if _, err := h.Snapshot(t.Context(), "t1", q); !errors.Is(err, v1.ErrElementStale) {
		t.Fatalf("previous window survived failed observation: %v", err)
	}
	if _, err := h.Screenshot(t.Context(), "t1"); err == nil {
		t.Fatal("PNG replaced the snapshot header scale")
	}
	if _, err := h.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Refresh(t.Context()); err == nil {
		t.Fatal("listing replaced the snapshot DPI")
	}
}

func TestStrictMappingIgnoresRejectedObservations(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cancelled := withDesktopScale(frameStep(t, "t1", "cancelled"), "2")
	write := cancelled.modify
	cancelled.modify = func(r *http.Response) { write(r); cancel() }
	h, _ := openScript(t, strictRequest("isolated"), frameStep(t, "t1", "o1"),
		withDesktopScale(frameStep(t, "t1", "o1"), "3"), cancelled,
		withDesktopScale(frameStep(t, "t1", "valid"), "1.25"))
	if _, err := h.Screenshot(t.Context(), "t1"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Screenshot(t.Context(), "t1"); err == nil {
		t.Fatal("published repeated observation")
	}
	if shot, err := h.Screenshot(ctx, "t1"); !errors.Is(err, context.Canceled) || shot.PNG != nil {
		t.Fatalf("accepted a cancelled observation: %v", err)
	}
	if _, err := h.Screenshot(t.Context(), "t1"); err != nil {
		t.Fatalf("rejected response supplied the mapping: %v", err)
	}
}

func TestStrictRefreshCombinesInteractiveDisplayEvidence(t *testing.T) {
	t.Parallel()
	req := strictRequest("read_only")
	created := strictSession(req)
	initial := strictOffer(req)
	origin := initial.Displays[0]
	origin.ScaleFactor = 0
	initial.Displays[0] = origin
	conflict := strictOffer(req)
	conflict.Desktops = []v1.DesktopSession{created}
	conflict.Desktops[0].Displays = []v1.DesktopDisplay{origin}
	conflict.Desktops[0].Displays[0].ScaleFactor = 2
	listed := strictOffer(req)
	listed.Desktops = []v1.DesktopSession{created}
	listed.Desktops[0].Displays = []v1.DesktopDisplay{origin}
	listed.Desktops[0].Displays[0].DPI = 144
	partial := windowSnapshot("", false)
	partial.Displays = []v1.DesktopDisplay{origin}
	changed := partial
	changed.Displays = []v1.DesktopDisplay{origin}
	changed.Displays[0].DPI = 96
	c := desktopScript(t,
		desktopStep{route: strictList, reply: initial},
		desktopStep{route: strictOpen, body: req, status: http.StatusCreated, reply: created},
		desktopStep{route: strictList, reply: conflict},
		desktopStep{route: strictList, reply: listed},
		desktopStep{route: strictSnapshot, reply: partial},
		desktopStep{route: strictSnapshot, reply: changed},
		withDesktopScale(desktopStep{route: strictSnapshot, reply: partial}, "2"),
	)
	h, receipt, err := c.OpenStrictDesktop(t.Context(), "m", req)
	if err != nil {
		t.Fatal(err)
	}
	receipt.Displays[0].X++
	if got, err := h.Refresh(t.Context()); err == nil || got.ID != "" {
		t.Fatal("accepted contradictory discovery and session scales")
	}
	if _, err := h.Refresh(t.Context()); err != nil {
		t.Fatalf("discovery scale and session DPI should complement each other: %v", err)
	}
	if _, err := h.Snapshot(t.Context(), "", v1.DesktopElementQuery{}); err != nil {
		t.Fatalf("snapshot omitted optional fields: %v", err)
	}
	for _, field := range []string{"session DPI", "discovery scale"} {
		if got, err := h.Snapshot(t.Context(), "", v1.DesktopElementQuery{}); err == nil || len(got.Windows) != 0 {
			t.Fatalf("read-only snapshot replaced %s", field)
		}
	}
}

func TestStrictRejectedRefreshKeepsBindingAndDropsFrame(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, steps, listing := privateMappingSteps()
	origin := v1.DesktopDisplay{ID: "d", Width: req.Width, Height: req.Height}
	bad := origin
	bad.X, bad.DPI = 200, 144
	late := listing(bad)
	late.modify = func(*http.Response) { cancel() }
	valid := origin
	valid.DPI = 96
	c := desktopScript(t, append(steps,
		late, listing(origin), frameStep(t, "t1", "o1"), listing(bad), listing(valid), frameStep(t, "t1", "o2"),
	)...)
	h, _, err := c.OpenStrictDesktop(t.Context(), "m", req)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := h.Refresh(ctx); !errors.Is(err, context.Canceled) || got.ID != "" {
		t.Fatalf("cancelled listing returned %q, %v", got.ID, err)
	}
	if _, err := h.Refresh(t.Context()); err != nil {
		t.Fatalf("cancelled listing supplied geometry: %v", err)
	}
	if _, err := h.Screenshot(t.Context(), "t1"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Refresh(t.Context()); err == nil {
		t.Fatal("accepted remapped origin")
	}
	if _, err := h.Screenshot(t.Context(), "t1"); err == nil {
		t.Fatal("unconfirmed session still usable")
	}
	if _, err := h.Refresh(t.Context()); err != nil {
		t.Fatalf("conflicting origin supplied DPI: %v", err)
	}
	if _, err := h.Action(t.Context(), strictClick()); err == nil {
		t.Fatal("restored stale observation after refresh")
	}
	if _, err := h.Screenshot(t.Context(), "t1"); err != nil {
		t.Fatalf("lost original lease after revalidation: %v", err)
	}
}

func TestStrictLateRefreshCannotPinDisplayAfterTransfer(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, steps, listing := privateMappingSteps()
	started, release := make(chan struct{}), make(chan struct{})
	late := listing(v1.DesktopDisplay{ID: "d", Width: req.Width, Height: req.Height, ScaleFactor: 2})
	late.modify = func(*http.Response) {
		close(started)
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	pub, key := desktopOperator(t)
	manual := v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1}
	click := strictClick()
	click.ControlToken, click.ExpectedEpoch = "t2", 2
	c := desktopScript(t, append(steps, late,
		desktopStep{route: strictControl, body: manual, authorize: pub, reply: strictTransfer("manual", "t2", 2)},
		frameStep(t, "t2", "o1"), desktopStep{route: strictAction, body: click, reply: strictReceipt("manual", 2)},
		withDesktopScale(frameStep(t, "t2", "o2"), "1"),
	)...)
	h, _, err := c.OpenStrictDesktop(ctx, "m", req)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := h.Refresh(ctx)
		done <- err
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := transferWithKey(ctx, h, key, manual); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Screenshot(ctx, "t2"); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err == nil {
		t.Fatal("accepted a superseded listing")
	}
	if _, err := h.Action(ctx, click); err != nil {
		t.Fatalf("late listing discarded current frame: %v", err)
	}
	if _, err := h.Screenshot(ctx, "t2"); err != nil {
		t.Fatalf("late listing supplied geometry: %v", err)
	}
}
