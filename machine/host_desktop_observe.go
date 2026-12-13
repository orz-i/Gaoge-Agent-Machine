package machine

import (
	"context"
	"errors"
	"fmt"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func (d *HostDesktop) selectDesktopDisplay(ctx context.Context, owner, id string, epoch, revision uint64) error {
	d.ownerMu.Lock()
	defer d.ownerMu.Unlock()
	if err := d.checkDesktopOwner(owner, owner == "agent"); err != nil {
		return err
	}
	if epoch != d.controlEpoch || revision != d.displayRevision {
		return ErrObservationRequired
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	display, err := findHostDisplay(d.state.Displays, id)
	if err != nil {
		return err
	}
	d.state.DisplayID = display.ID
	w, h := d.desktopCaptureBounds()
	d.state.Width, d.state.Height = hostFrameSize(display.Width, display.Height, w, h)
	d.displayRevision++
	d.invalidateDesktopElements()
	d.observationNeeded = true
	d.castMu.Lock()
	d.castLast = nil
	d.castRevision++
	d.castMu.Unlock()
	d.notifyDesktopState()
	return nil
}

func (d *HostDesktop) SelectDisplay(ctx context.Context, id string) error {
	return d.ManualInput(ctx, v1.DesktopAction{Kind: "select_display", DisplayID: id})
}

func (d *HostDesktop) observationContext(ctx context.Context) error {
	if ctx == nil {
		return errors.New("desktop observation context is required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if d.ctx.Err() != nil {
		return ErrClosed
	}
	return nil
}

func (d *HostDesktop) Snapshot(ctx context.Context) (v1.DesktopSnapshot, error) {
	return d.SnapshotWithQuery(ctx, DesktopElementQuery{})
}

func (d *HostDesktop) SnapshotWithQuery(ctx context.Context, query DesktopElementQuery) (v1.DesktopSnapshot, error) {
	if err := query.Validate(); err != nil {
		return v1.DesktopSnapshot{}, err
	}
	if err := d.observationContext(ctx); err != nil {
		return v1.DesktopSnapshot{}, err
	}
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(d.ctx, cancel)
	defer func() { stop(); cancel() }()
	before, revision := d.desktopObservationFence()
	active, windows, err := d.driver.windows(before.Displays)
	if err != nil {
		d.setDesktopLocked(errors.Is(err, ErrDesktopLocked))
		return v1.DesktopSnapshot{}, err
	}
	var elements DesktopAccessibilityResult
	if query.WantsElements() {
		display, findErr := findHostDisplay(before.Displays, before.DisplayID)
		if findErr != nil {
			return v1.DesktopSnapshot{}, findErr
		}
		elements, err = d.a11y.queryElements(ctx, query.withDefaults(), active, windows, display, before.Width, before.Height)
		if err != nil {
			if errors.Is(err, ErrDesktopLocked) {
				d.setDesktopLocked(true)
			}
			return v1.DesktopSnapshot{}, err
		}
	}
	if err := d.observationContext(ctx); err != nil {
		return v1.DesktopSnapshot{}, err
	}
	d.ownerMu.Lock()
	if query.WantsElements() && (before.ControlEpoch != d.controlEpoch || revision != d.displayRevision) {
		d.ownerMu.Unlock()
		return v1.DesktopSnapshot{}, ErrDesktopElementStale
	}
	var snapshotElements []v1.DesktopUIElement
	if query.WantsElements() {
		snapshotElements = d.storeDesktopElements(elements)
	}
	d.state.ActiveWindow, d.state.Windows, d.state.DesktopLocked = active, windows, false
	d.acknowledgeDesktopObservation(before, revision)
	d.state.ObservationID = fmt.Sprintf("desktop-observation-%d", d.actionID.Add(1))
	result := d.stateLocked()
	if query.WantsElements() {
		result.Elements = snapshotElements
		result.ElementsWindowID = elements.WindowID
		result.ElementsTruncated = elements.Truncated
	}
	d.ownerMu.Unlock()
	d.notifyDesktopState()
	return result, nil
}

func (d *HostDesktop) desktopObservationFence() (v1.DesktopSnapshot, uint64) {
	d.ownerMu.RLock()
	defer d.ownerMu.RUnlock()
	return d.stateLocked(), d.displayRevision
}

func (d *HostDesktop) acknowledgeDesktopObservation(before v1.DesktopSnapshot, revision uint64) {
	if d.owner == "agent" && d.controlEpoch == before.ControlEpoch && d.displayRevision == revision {
		d.observationNeeded = false
	}
}

func (d *HostDesktop) Screenshot(ctx context.Context) ([]byte, error) {
	data, _, _, _, err := d.ScreenshotDisplay(ctx, "")
	return data, err
}

// ScreenshotDisplay does not change the selected input display. An observation
// of a different monitor cannot acknowledge the selected display's input fence.
func (d *HostDesktop) ScreenshotDisplay(ctx context.Context, id string) ([]byte, int, int, string, error) {
	if err := d.observationContext(ctx); err != nil {
		return nil, 0, 0, "", err
	}
	before, revision := d.desktopObservationFence()
	if id == "" {
		id = before.DisplayID
	}
	display, err := findHostDisplay(before.Displays, id)
	if err != nil {
		return nil, 0, 0, "", err
	}
	d.captureMu.Lock()
	w, h := d.maxWidth, d.maxHeight
	if id == before.DisplayID {
		w, h = d.desktopCaptureBounds()
	}
	frame, err := d.driver.capture(display, w, h, "png", 60, nil)
	d.captureMu.Unlock()
	if err != nil {
		d.setDesktopLocked(errors.Is(err, ErrDesktopLocked))
		return nil, 0, 0, "", err
	}
	if err := d.observationContext(ctx); err != nil {
		return nil, 0, 0, "", err
	}
	d.ownerMu.Lock()
	if id == before.DisplayID && revision == d.displayRevision {
		d.updateDesktopFrameSize(frame.width, frame.height)
		d.acknowledgeDesktopObservation(before, d.displayRevision)
	}
	d.state.DesktopLocked = false
	d.ownerMu.Unlock()
	d.notifyDesktopState()
	return frame.data, frame.width, frame.height, display.ID, nil
}

func (d *HostDesktop) desktopCaptureBounds() (int, int) {
	d.castMu.Lock()
	defer d.castMu.Unlock()
	if d.castWidth > 0 && d.castHeight > 0 {
		return d.castWidth, d.castHeight
	}
	return d.maxWidth, d.maxHeight
}

func (d *HostDesktop) setDesktopLocked(locked bool) {
	d.ownerMu.Lock()
	changed := d.state.DesktopLocked != locked
	d.state.DesktopLocked = locked
	if changed {
		d.observationNeeded = true
		d.displayRevision++
		d.invalidateDesktopElements()
		if d.activeCancel != nil {
			d.activeCancel()
		}
	}
	d.ownerMu.Unlock()
	if changed {
		d.notifyDesktopState()
	}
}

// Refreshing metadata never acknowledges the agent's observation requirement.
func (d *HostDesktop) refreshDesktopWindows() {
	before := d.CachedState()
	active, windows, err := d.driver.windows(before.Displays)
	if err != nil {
		d.setDesktopLocked(errors.Is(err, ErrDesktopLocked))
		return
	}
	d.ownerMu.Lock()
	changed := !sameDesktopWindow(d.state.ActiveWindow, active)
	d.state.ActiveWindow, d.state.Windows = active, windows
	d.ownerMu.Unlock()
	if changed {
		d.notifyDesktopState()
	}
}

func sameDesktopWindow(left, right *v1.DesktopWindow) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}
