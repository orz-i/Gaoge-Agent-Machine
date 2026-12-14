package hostdesktop

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"
	"unicode/utf8"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
)

// Keep the shared errors.Is classification while returning desktop-specific text.
type desktopControlError struct {
	kind    error
	message string
}

func (e *desktopControlError) Error() string        { return e.message }
func (e *desktopControlError) Is(target error) bool { return target == e.kind }

var (
	ErrDesktopManualControl       = &desktopControlError{ErrManualControl, "desktop is under manual control"}
	ErrDesktopObservationRequired = &desktopControlError{ErrObservationRequired, "desktop view changed; capture a fresh snapshot or screenshot first"}
	errDesktopDisplayChanged      = fmt.Errorf("%w: display geometry changed", ErrDesktopObservationRequired)
	desktopControlErrors          = control.Errors{
		Manual:      ErrDesktopManualControl,
		Observation: ErrDesktopObservationRequired,
		NotManual:   "desktop is not under manual control",
	}
)

func (d *HostDesktop) checkDesktopOwner(owner string, observe bool) error {
	unavailable := d.captureErr
	if unavailable == nil && d.state.DesktopLocked {
		unavailable = ErrDesktopLocked
	}
	return d.lease.CheckLocked(owner, observe, unavailable, desktopControlErrors)
}

func (d *HostDesktop) desktopOperation(ctx context.Context) (context.Context, func(), error) {
	if ctx == nil {
		return nil, nil, errors.New("desktop operation context is required")
	}
	return control.Operation(ctx, d.ctx, d.gate, control.InheritRequest)
}

func (d *HostDesktop) runDesktopAction(ctx context.Context, owner string, action v1.DesktopAction) (string, error) {
	d.lease.RLock()
	epoch, revision := d.lease.EpochLocked(), d.displayRevision
	generation := d.elementsGeneration
	err := d.checkDesktopOwner(owner, owner == "agent")
	d.lease.RUnlock()
	if err != nil {
		return "", err
	}
	op, done, err := d.desktopOperation(ctx)
	if err != nil {
		return "", err
	}
	defer done()
	op, cancel := context.WithCancel(op)
	defer cancel()
	d.lease.Lock()
	d.lease.SetActiveLocked(cancel)
	if owner == "agent" {
		d.agentActive = true
	}
	state := d.stateLocked()
	d.lease.Unlock()
	defer func() {
		d.lease.Lock()
		d.lease.SetActiveLocked(nil)
		if owner == "agent" {
			d.agentActive = false
			d.lastAgentActionAt = time.Now()
		}
		d.lease.Unlock()
	}()
	if action.DisplayID != "" && action.Kind != "select_display" && action.DisplayID != state.DisplayID {
		return "", errors.New("select the requested desktop display before sending input")
	}
	dispatch := d.desktopDispatch(op, owner, epoch, revision, generation, action.Ref != "")
	if err := dispatch(func() error { return nil }); err != nil {
		return "", err
	}
	display, err := findHostDisplay(state.Displays, state.DisplayID)
	if err != nil {
		return "", err
	}
	method, err := d.dispatchDesktopAction(op, owner, action, state, display, epoch, revision, dispatch)
	// Changing the display deliberately advances the fence and requires a new
	// observation. It must not fail its own post-dispatch fence.
	if action.Kind == "select_display" {
		return method, err
	}
	// A concurrent takeover takes precedence in the response, but cannot
	// hide a lock or recording denial from the next owner.
	d.setDesktopUnavailableAtRevision(err, revision)
	fenceErr := dispatch(func() error { return nil })
	if errors.Is(err, ErrDesktopInputPermissionRequired) {
		d.refreshDesktopAccessibility(revision, generation)
	}
	if fenceErr != nil {
		return method, fenceErr
	}
	return method, err
}

// A denied post or missing listener can still leave AX tree access intact.
// Check after the dispatch fence so revocation doesn't mask the permission error.
func (d *HostDesktop) refreshDesktopAccessibility(revision, generation uint64) {
	info := d.a11y.info()
	d.lease.Lock()
	if d.displayRevision != revision || d.elementsGeneration != generation || d.ctx.Err() != nil {
		d.lease.Unlock()
		return
	}
	changed := d.updateDesktopAccessibilityLocked(info)
	d.lease.Unlock()
	if changed {
		d.events.NotifyState()
	}
}

func (d *HostDesktop) dispatchDesktopAction(ctx context.Context, owner string, action v1.DesktopAction, state v1.DesktopSnapshot, display v1.DesktopDisplay, epoch, revision uint64, dispatch func(func() error) error) (string, error) {
	if action.Kind != "select_display" && action.Kind != "wait" {
		return d.routeDesktopAction(ctx, action, state, display, dispatch)
	}
	if action.Ref != "" || action.Mode == "accessibility" || action.Mode == "background" {
		return "", ErrDesktopActionUnsupported
	}
	if action.Kind == "select_display" {
		return "session", d.selectDesktopDisplay(ctx, owner, action.DisplayID, epoch, revision)
	}
	return "session", waitHostDesktop(ctx, action.WaitMs)
}

func (d *HostDesktop) desktopDispatch(ctx context.Context, owner string, epoch, revision, generation uint64, elementAction bool) func(func() error) error {
	return func(input func() error) error {
		d.lease.RLock()
		defer d.lease.RUnlock()
		if d.ctx.Err() != nil {
			return ErrClosed
		}
		if err := d.checkDesktopOwner(owner, owner == "agent"); err != nil {
			return err
		}
		if d.lease.EpochLocked() != epoch || d.displayRevision != revision {
			return ErrDesktopObservationRequired
		}
		if elementAction && d.elementsGeneration != generation {
			return ErrDesktopElementStale
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return input()
	}
}

func waitHostDesktop(ctx context.Context, ms int) error {
	timer := time.NewTimer(time.Duration(ms) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

var hostActionKinds = map[string]string{
	"click": "click", "double_click": "double_click", "right_click": "right_click",
	"move": "", "drag": "drag", "scroll": "scroll", "type": "type", "key": "key",
	"press": "key", "hotkey": "hotkey", "focus_window": "focus_window", "select_display": "select_display", "wait": "wait",
	"invoke": "invoke", "set_value": "set_value", "toggle": "toggle", "select": "select", "expand": "expand", "collapse": "collapse", "focus": "focus",
}

var hostElementRefPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func validateHostAction(action v1.DesktopAction) error {
	if _, ok := hostActionKinds[action.Kind]; !ok {
		return errors.New("unsupported desktop action")
	}
	if err := validateHostActionTarget(action); err != nil {
		return err
	}
	if len(action.Text) > 16<<10 || !utf8.ValidString(action.Text) {
		return errors.New("desktop text must be valid UTF-8 and at most 16 KiB")
	}
	if action.WaitMs < 0 || action.WaitMs > 10000 {
		return errors.New("desktop wait must be 0..10000 ms")
	}
	if len(action.Keys) > 16 || len(action.Modifiers) > 8 || len(action.WindowTitle) > 1024 {
		return errors.New("desktop action exceeds input bounds")
	}
	if err := validateHostActionCoordinates(action); err != nil {
		return err
	}
	return nil
}

func validateHostActionTarget(action v1.DesktopAction) error {
	switch action.Mode {
	case "", "auto", "accessibility", "background", "input":
	default:
		return errors.New("unsupported desktop action mode")
	}
	if action.Ref != "" && !hostElementRefPattern.MatchString(action.Ref) {
		return errors.New("invalid desktop element reference")
	}
	return nil
}

func validateHostActionCoordinates(action v1.DesktopAction) error {
	if err := validateDesktopCoordSpace(action.CoordSpace); err != nil {
		return err
	}
	for _, value := range []float64{action.X, action.Y, action.EndX, action.EndY} {
		if err := validateDesktopCoordValue(value, action.CoordSpace); err != nil {
			return err
		}
	}
	for _, value := range []int{action.DeltaX, action.DeltaY} {
		if value < -100000 || value > 100000 {
			return errors.New("desktop input coordinates exceed bounds")
		}
	}
	return nil
}

func (d *HostDesktop) desktopActionGesture(action v1.DesktopAction) v1.DesktopGesture {
	gesture := v1.DesktopGesture{
		ActionID:   fmt.Sprintf("desktop-action-%d", d.actionID.Add(1)),
		Kind:       action.Kind,
		Label:      hostActionKinds[action.Kind],
		Phase:      "target",
		CoordSpace: "normalized",
	}
	state := d.CachedState()
	display, err := findHostDisplay(state.Displays, state.DisplayID)
	if err != nil {
		return gesture
	}
	if hostPointerInput(action) {
		if point, ok := desktopPointNormalized(action.X, action.Y, action.CoordSpace, state.Width, state.Height, display); ok {
			gesture.Point = point
		}
	}
	if action.Ref != "" {
		if target, resolveErr := d.resolveDesktopElement(action.Ref); resolveErr == nil {
			if bbox := desktopGestureNormBBox(target.Element.Bounds, display); bbox != nil {
				gesture.BBox = bbox
				gesture.Point = &v1.BrowserPoint{X: bbox.X + bbox.Width/2, Y: bbox.Y + bbox.Height/2}
			}
		}
	}
	return gesture
}

func (d *HostDesktop) ExecuteAction(ctx context.Context, action v1.DesktopAction) (v1.DesktopActionResult, error) {
	if err := validateHostAction(action); err != nil {
		return v1.DesktopActionResult{}, err
	}
	gesture := d.desktopActionGesture(action)
	d.emitDesktopGesture(gesture)
	gesture.Phase = "dispatched"
	d.emitDesktopGesture(gesture)
	method, err := d.runDesktopAction(ctx, "agent", action)
	gesture.Phase = "completed"
	if err != nil {
		gesture.Phase = "failed"
	}
	d.emitDesktopGesture(gesture)
	if err == nil {
		d.refreshDesktopWindows()
	}
	state := d.CachedState()
	result := hostDesktopResult(state, err == nil)
	result.Method = method
	return result, err
}

func hostPointerInput(action v1.DesktopAction) bool {
	switch action.Kind {
	case "click", "double_click", "right_click", "move", "drag", "scroll":
		return true
	case "down", "up":
		return action.Button != ""
	}
	return false
}

func activeWindowDisplayLabel(win *v1.DesktopWindow) string {
	if win == nil {
		return ""
	}
	if win.Title != "" {
		return win.Title
	}
	if win.ProcessName != "" {
		return win.ProcessName
	}
	return win.ID
}

func hostDesktopResult(state v1.DesktopSnapshot, ok bool) v1.DesktopActionResult {
	result := v1.DesktopActionResult{OK: ok, ControlOwner: state.ControlOwner, ControlEpoch: state.ControlEpoch, ObservationNeeded: state.ObservationNeeded, DisplayID: state.DisplayID, Width: state.Width, Height: state.Height, DesktopLocked: state.DesktopLocked}
	result.ActiveWindow = activeWindowDisplayLabel(state.ActiveWindow)
	return result
}

func (d *HostDesktop) Click(ctx context.Context, x, y int) error {
	_, err := d.ExecuteAction(ctx, v1.DesktopAction{Kind: "click", X: float64(x), Y: float64(y)})
	return err
}

func (d *HostDesktop) Type(ctx context.Context, text string) error {
	_, err := d.ExecuteAction(ctx, v1.DesktopAction{Kind: "type", Text: text})
	return err
}

func (d *HostDesktop) Key(ctx context.Context, key string) error {
	_, err := d.ExecuteAction(ctx, v1.DesktopAction{Kind: "key", Key: key})
	return err
}

// ManualInput also accepts down/up, char and paste for a live operator.
func (d *HostDesktop) ManualInput(ctx context.Context, action v1.DesktopAction) error {
	validation := action
	if action.Kind == "down" || action.Kind == "up" {
		validation.Kind = "key"
	}
	if action.Kind == "char" || action.Kind == "paste" {
		validation.Kind = "type"
	}
	if err := validateHostAction(validation); err != nil {
		return err
	}
	_, err := d.runDesktopAction(ctx, "manual", action)
	return err
}
