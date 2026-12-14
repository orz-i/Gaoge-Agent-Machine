package hostdesktop

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/desktop"
)

type strictReference struct {
	window v1.DesktopWindow
	target DesktopResolvedElement
}

func strictError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, desktop.ErrEvidenceLost):
		return err
	case errors.Is(err, ErrDesktopInputPermissionRequired), errors.Is(err, ErrDesktopCapturePermissionRequired),
		errors.Is(err, ErrDesktopAccessibilityUnavailable), errors.Is(err, ErrDesktopInputBlocked), errors.Is(err, errDesktopDisplayChanged):
		return errors.Join(desktop.ErrEvidenceLost, err)
	case errors.Is(err, ErrDesktopLocked):
		return errors.Join(desktop.ErrLocked, err)
	case errors.Is(err, ErrDesktopElementNotFound), errors.Is(err, ErrDesktopElementStale), errors.Is(err, ErrDesktopActionUnsupported):
		return errors.Join(v1.ErrElementStale, err)
	case errors.Is(err, ErrDesktopHotkeyBlocked):
		return errors.Join(control.ErrStaleObservation, err)
	default:
		return err
	}
}

func (a *strictHost) Binding(ctx context.Context, target desktop.Target) (desktop.Binding, error) {
	b, err := a.binding(ctx, target)
	if err != nil {
		a.discardView()
		return desktop.Binding{}, strictError(err)
	}
	return b, nil
}

func (a *strictHost) binding(ctx context.Context, target desktop.Target) (desktop.Binding, error) {
	if a.needs.shared && target.Action.Kind != "" && !a.active.Load() {
		return desktop.Binding{}, ErrDesktopInputPermissionRequired
	}
	s, err := a.inspect(ctx)
	if err != nil {
		return desktop.Binding{}, err
	}
	view, err := a.readView(ctx, s.displays, target)
	if err != nil {
		return desktop.Binding{}, err
	}
	// AX/UIA and window enumeration can block. A permission, login, listener
	// or display change during that work must precede publication or dispatch.
	if a.needs.windows || a.needs.shared {
		after, err := a.inspect(ctx)
		if err != nil {
			return desktop.Binding{}, err
		}
		if after.instance != s.instance {
			return desktop.Binding{}, desktop.ErrEvidenceLost
		}
	}
	return desktop.Binding{MachineID: "local", Instance: s.instance, View: view, Display: a.display, Bound: a.bound}, ctx.Err()
}

func (a *strictHost) inspect(ctx context.Context) (strictStatus, error) {
	s, err := a.platform.inspect(ctx, a.needs)
	if err != nil {
		return strictStatus{}, err
	}
	return s, a.verifyStatus(s)
}

func (a *strictHost) verifyStatus(s strictStatus) error {
	offer, ok := s.offer(a.bound.InputPolicy)
	if !ok || !offer.Covers(a.bound) || s.instance == "" {
		return errors.Join(desktop.ErrEvidenceLost, v1.ErrCapabilityUnavailable, s.denied)
	}
	if !strictDisplayMatches(s.displays, a.display) {
		return errDesktopDisplayChanged
	}
	if a.needs.tree {
		if _, ok := a.host.a11y.(strictAccessibility); !ok || !a.host.a11y.info().Supported {
			return ErrDesktopAccessibilityUnavailable
		}
	}
	if a.active.Load() && !a.native.overrideReady() {
		return ErrDesktopInputPermissionRequired
	}
	return nil
}

func strictDisplayMatches(displays []v1.DesktopDisplay, bound v1.DesktopDisplay) bool {
	found := false
	for _, d := range displays {
		if d.ID == bound.ID {
			if found || d != bound {
				return false
			}
			found = true
		}
	}
	return found
}

func (a *strictHost) readView(ctx context.Context, displays []v1.DesktopDisplay, target desktop.Target) (string, error) {
	if !a.needs.windows && !a.needs.shared {
		return a.display.ID, nil
	}
	active, windows, err := a.native.windows(displays)
	if err != nil {
		return "", err
	}
	snapshot, err := strictWindows(a.display, active, windows)
	if err != nil {
		return "", err
	}
	a.snapshot = snapshot
	if target.WindowID != "" {
		if err := a.checkWindow(ctx, target); err != nil {
			return "", err
		}
	}
	visible := overlappingWindows(a.display, windows)
	var focus string
	if a.needs.shared {
		focus, err = a.sharedFocus(ctx, target, visible)
		if err != nil {
			return "", err
		}
	}
	if target.Action.Kind != "" || focus != "" {
		if err := a.recheckWindows(displays, visible); err != nil {
			return "", err
		}
	}
	starts, err := a.processStarts(target)
	if err != nil {
		return "", err
	}
	// Window order includes occlusion. No titles or native ids leave the driver
	// as part of the session's observation proof.
	view := sha256.Sum256([]byte(fmt.Sprintf("%#v/%q/%v", visible, focus, starts)))
	return string(view[:]), nil
}

// A popup or focus change during a slow provider lookup invalidates the
// original hit and the foreground queue, even if the provider answered OK.
func (a *strictHost) recheckWindows(displays []v1.DesktopDisplay, before []v1.DesktopWindow) error {
	active, windows, err := a.native.windows(displays)
	if err != nil {
		return err
	}
	if _, err := strictWindows(a.display, active, windows); err != nil {
		return err
	}
	if !slices.Equal(before, overlappingWindows(a.display, windows)) {
		return control.ErrStaleObservation
	}
	return nil
}

// Pin the process generation from list to tree and from frame to input. An
// inaccessible process can be listed but cannot authorize a tree or an action.
func (a *strictHost) processStarts(t desktop.Target) (map[int]int64, error) {
	starts := make(map[int]int64)
	for _, w := range a.snapshot.Windows {
		if !a.needs.tree && (!a.needs.shared || !w.Active) {
			continue
		}
		if _, ok := starts[w.PID]; ok {
			continue
		}
		start, err := a.native.processStart(w.PID)
		if err != nil || start <= 0 {
			if w.ID == t.WindowID || a.needs.shared && w.Active && t.Action.Kind != "" {
				return nil, errors.Join(v1.ErrElementStale, err)
			}
			continue
		}
		starts[w.PID] = start
	}
	return starts, nil
}

// A window assigned to another monitor can still cover the selected frame.
// Include it in occlusion checks and the view digest, never in the public list.
func overlappingWindows(d v1.DesktopDisplay, windows []v1.DesktopWindow) []v1.DesktopWindow {
	var visible []v1.DesktopWindow
	for _, w := range windows {
		if _, ok := clipDesktopRectToDisplay(w.Bounds, d); ok && !w.Minimized {
			visible = append(visible, w)
		}
	}
	return visible
}

func strictWindows(d v1.DesktopDisplay, active *v1.DesktopWindow, all []v1.DesktopWindow) (v1.DesktopSnapshot, error) {
	s := v1.DesktopSnapshot{Displays: []v1.DesktopDisplay{d}, DisplayID: d.ID, Width: d.Width, Height: d.Height, Windows: []v1.DesktopWindow{}}
	seen := make(map[string]bool)
	for _, w := range all {
		if w.ID != "" && seen[w.ID] {
			return v1.DesktopSnapshot{}, v1.ErrElementStale
		}
		seen[w.ID] = true
		if w.ID == "" || w.PID <= 0 || w.Minimized || w.DisplayID != d.ID {
			continue
		}
		if _, ok := clipDesktopRectToDisplay(w.Bounds, d); !ok {
			return v1.DesktopSnapshot{}, v1.ErrElementStale
		}
		if w.Active {
			if active == nil || w != *active || s.ActiveWindow != nil {
				return v1.DesktopSnapshot{}, v1.ErrElementStale
			}
			s.ActiveWindow = new(w)
		}
		s.Windows = append(s.Windows, w)
	}
	return s, nil
}

func (a *strictHost) window(id string) (v1.DesktopWindow, error) {
	for _, w := range a.snapshot.Windows {
		if w.ID == id {
			return w, nil
		}
	}
	return v1.DesktopWindow{}, v1.ErrElementStale
}

func (a *strictHost) checkWindow(ctx context.Context, t desktop.Target) error {
	w, err := a.window(t.WindowID)
	if err != nil || t.Ref == "" {
		return err
	}
	r, ok := a.elements[t.Ref]
	if !ok || r.window != w || !slices.Contains(r.target.Element.Actions, t.Action.Kind) {
		return v1.ErrElementStale
	}
	return a.semantic(ctx, r, v1.DesktopAction{Kind: t.Action.Kind, Mode: t.Action.Mode, Ref: t.Ref, WindowID: t.WindowID}, nil)
}

// The gate keeps the epoch stable during capture. Arm local intervention
// before the native read, including while the first frame is in flight.
func (a *strictHost) beginCapture() {
	a.discardTree()
	a.clickTarget = ""
	if a.needs.shared {
		d := a.host
		d.lease.Lock()
		d.sharedCaptureEpoch = d.lease.EpochLocked()
		d.lease.Unlock()
	}
}

func (a *strictHost) Screenshot(ctx context.Context) (v1.DesktopScreenshotResult, error) {
	d := a.display
	if !a.needs.screenshot || a.host.ctx.Err() != nil {
		return v1.DesktopScreenshotResult{}, v1.ErrCapabilityUnavailable
	}
	a.beginCapture()
	f, err := a.native.capture(ctx, d, d.Width, d.Height, "png", 0, nil)
	if err != nil {
		return v1.DesktopScreenshotResult{}, strictError(err)
	}
	if f.width != d.Width || f.height != d.Height {
		return v1.DesktopScreenshotResult{}, strictError(errDesktopDisplayChanged)
	}
	return v1.DesktopScreenshotResult{
		DisplayID: d.ID, PNG: f.data, Width: f.width, Height: f.height,
		DisplayWidth: d.Width, DisplayHeight: d.Height, ScaleFactor: d.ScaleFactor,
	}, nil
}

func (a *strictHost) Snapshot(ctx context.Context, q v1.DesktopElementQuery) (v1.DesktopSnapshot, error) {
	if err := a.bound.ValidateSnapshot(q); err != nil {
		return v1.DesktopSnapshot{}, err
	}
	a.beginCapture()
	s := a.snapshot // freshly enumerated by Binding on this gate
	if !q.IncludeTree {
		return s, nil
	}
	w, err := a.window(q.WindowID)
	if err != nil {
		return v1.DesktopSnapshot{}, err
	}
	engine, ok := a.host.a11y.(strictAccessibility)
	if !ok {
		return v1.DesktopSnapshot{}, strictError(ErrDesktopAccessibilityUnavailable)
	}
	result, err := engine.strictTree(ctx, w, a.display, q.WithDefaults())
	if err != nil {
		a.discardTree()
		return v1.DesktopSnapshot{}, strictError(err)
	}
	if result.WindowID != w.ID || !result.Info.Supported {
		a.discardTree()
		return v1.DesktopSnapshot{}, v1.ErrElementStale
	}
	result.Info.BackgroundDispatch = false
	s.Accessibility, s.ElementsWindowID, s.ElementsTruncated = &result.Info, w.ID, result.Truncated
	s.Elements, err = a.indexTree(w, result.Elements)
	if err != nil || a.bound.InputPolicy != v1.DesktopPolicyTargeted {
		a.discardTree()
	}
	return s, err
}

func (a *strictHost) indexTree(w v1.DesktopWindow, nodes []DesktopResolvedElement) ([]v1.DesktopUIElement, error) {
	// Even a canceled read can have completed its native traversal. Do not
	// let a local e1 from it alias a previously published, still current e1.
	ids := make(map[string]string, len(nodes))
	for _, node := range nodes {
		e := node.Element
		if e.WindowID != w.ID || e.Ref == "" || ids[e.Ref] != "" {
			return nil, v1.ErrElementStale
		}
		ids[e.Ref] = rand.Text()
	}
	refs := make(map[string]strictReference, len(nodes))
	public := make([]v1.DesktopUIElement, 0, len(nodes))
	for _, node := range nodes {
		e := &node.Element
		e.Ref, e.ParentRef = ids[e.Ref], ids[e.ParentRef]
		if e.Password {
			e.Value = ""
		}
		e.FrameBounds = desktopFrameBounds(e.Bounds, a.display, a.display.Width, a.display.Height)
		e.NormBounds = desktopNormBounds(e.Bounds, a.display)
		e.Actions = a.allowedActions(*e, w)
		refs[e.Ref] = strictReference{w, node}
		public = append(public, *e)
	}
	if a.bound.InputPolicy == v1.DesktopPolicyTargeted {
		a.elements = refs
	}
	return cloneDesktopElements(public), nil
}

func (a *strictHost) allowedActions(e v1.DesktopUIElement, w v1.DesktopWindow) []string {
	if !e.Enabled || e.Password || e.Offscreen || !strictControlBounds(e.Bounds, w.Bounds, a.display) {
		return nil
	}
	var actions []string
	for _, spec := range a.bound.Actions {
		if spec.Mode == "accessibility" && slices.Contains(e.Actions, spec.Kind) && (!e.ReadOnly || spec.Kind != "set_value") {
			actions = append(actions, spec.Kind)
		}
	}
	return actions
}
