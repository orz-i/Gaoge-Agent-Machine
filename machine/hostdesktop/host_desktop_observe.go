package hostdesktop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
)

type DesktopScreenshotOptions = v1.DesktopScreenshotOptions

type DesktopScreenshotResult = v1.DesktopScreenshotResult

// Some drivers report display geometry in logical units. Others already use
// physical pixels, even when the desktop has a non-unit UI scale.
type hostDesktopCaptureSizer interface {
	capturePixels(v1.DesktopDisplay) (int, int)
}

func (d *HostDesktop) sessionFrameSize(display v1.DesktopDisplay) (int, int) {
	w, h := display.Width, display.Height
	if sizer, ok := d.driver.(hostDesktopCaptureSizer); ok {
		w, h = sizer.capturePixels(display)
	}
	return hostFrameSize(w, h, d.maxWidth, d.maxHeight)
}

func sameDesktopDisplays(left, right []v1.DesktopDisplay) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}

func (d *HostDesktop) refreshDesktopTopology() bool {
	changed, err := d.refreshDesktopTopologyWithCancel(true)
	return err == nil && changed
}

func (d *HostDesktop) refreshDesktopTopologyWithCancel(cancelActive bool) (bool, error) {
	d.snapshotMu.RLock()
	defer d.snapshotMu.RUnlock()
	if d.ctx.Err() != nil {
		return false, ErrClosed
	}
	d.lease.RLock()
	revision := d.displayRevision
	d.lease.RUnlock()
	displays, err := d.driver.displays()
	if err != nil {
		d.setDesktopUnavailableAtRevision(err, revision)
		return false, err
	}
	if len(displays) == 0 {
		return false, nil
	}
	d.lease.Lock()
	if d.displayRevision != revision {
		err := d.staleObservationLocked(false)
		d.lease.Unlock()
		return false, err
	}
	if sameDesktopDisplays(d.state.Displays, displays) {
		d.lease.Unlock()
		return false, nil
	}
	d.state.Displays = displays
	selected, findErr := findHostDisplay(displays, d.state.DisplayID)
	if findErr != nil {
		selected = displays[0]
		d.state.DisplayID = selected.ID
	}
	d.state.Width, d.state.Height = d.sessionFrameSize(selected)
	d.invalidateDisplayLocked(cancelActive)
	d.lease.Unlock()
	d.events.NotifyState()
	control.OfferLatest(d.castWake, struct{}{})
	return true, nil
}

func (d *HostDesktop) invalidateDisplayLocked(cancelActive bool) {
	d.displayRevision++
	d.state.ObservationID = ""
	d.invalidateDesktopElements()
	d.lease.RequireObservationLocked(cancelActive)
	d.castMu.Lock()
	d.discardFramesLocked()
	d.castMu.Unlock()
	if input, ok := d.driver.(interface{ displayInvalidated() }); ok {
		input.displayInvalidated()
	}
}

func (d *HostDesktop) discardFramesLocked() {
	d.castLast = nil
	d.castRevision++
	close(d.castInvalidated)
	d.castInvalidated = make(chan struct{})
	for frames := range d.castSubscribers {
		select {
		case <-frames:
		default:
		}
	}
}

func (d *HostDesktop) selectDesktopDisplay(ctx context.Context, owner, id string, epoch, revision uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	refreshed, refreshErr := d.refreshDesktopTopologyWithCancel(false)
	if refreshErr != nil {
		return refreshErr
	}
	d.lease.Lock()
	expectedRevision := revision
	if refreshed {
		expectedRevision++
	}
	if err := d.checkDesktopOwner(owner, owner == "agent" && !refreshed); err != nil {
		d.lease.Unlock()
		return err
	}
	if epoch != d.lease.EpochLocked() || d.displayRevision != expectedRevision {
		d.lease.Unlock()
		return ErrDesktopObservationRequired
	}
	if err := ctx.Err(); err != nil {
		d.lease.Unlock()
		return err
	}
	display, err := findHostDisplay(d.state.Displays, id)
	if err != nil {
		d.lease.Unlock()
		return err
	}
	d.state.DisplayID = display.ID
	d.state.Width, d.state.Height = d.sessionFrameSize(display)
	d.invalidateDisplayLocked(false)
	d.lease.Unlock()
	d.events.NotifyState()
	control.OfferLatest(d.castWake, struct{}{})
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
	if _, err := d.refreshDesktopTopologyWithCancel(true); err != nil {
		return v1.DesktopSnapshot{}, err
	}
	before := d.desktopObservationFence()
	d.snapshotMu.RLock()
	defer d.snapshotMu.RUnlock()
	if err := d.observationContext(ctx); err != nil {
		return v1.DesktopSnapshot{}, err
	}
	active, windows, err := d.driver.windows(before.Displays)
	if err != nil {
		d.setDesktopUnavailableAtRevision(err, before.revision)
		return v1.DesktopSnapshot{}, err
	}
	before.ActiveWindow, before.Windows = active, windows
	elements, err := d.queryDesktopElements(ctx, query, before.DesktopSnapshot)
	if err != nil {
		d.setDesktopUnavailableAtRevision(err, before.revision)
	}
	return d.commitDesktopSnapshot(ctx, before, query.WantsElements(), elements, err)
}

func (d *HostDesktop) commitDesktopSnapshot(ctx context.Context, before desktopObservation, wantsElements bool, elements DesktopAccessibilityResult, queryErr error) (v1.DesktopSnapshot, error) {
	accessibility := d.a11y.info()
	d.lease.Lock()
	defer d.lease.Unlock()
	if err := d.observationContext(ctx); err != nil {
		return v1.DesktopSnapshot{}, err
	}
	if before.revision != d.displayRevision || (wantsElements && before.generation != d.elementsGeneration) {
		return v1.DesktopSnapshot{}, d.staleObservationLocked(wantsElements)
	}
	if wantsElements && !accessibility.Supported {
		queryErr = ErrDesktopAccessibilityUnavailable
	}
	if queryErr != nil {
		// A failed tree read cannot acknowledge handback or restore capture.
		d.invalidateDesktopElements()
		d.state.Accessibility = &accessibility
		d.events.NotifyState()
		return v1.DesktopSnapshot{}, queryErr
	}
	d.clearDesktopUnavailableLocked()
	var snapshotElements []v1.DesktopUIElement
	if wantsElements {
		snapshotElements = d.storeDesktopElements(elements)
	}
	if wantsElements || before.generation == d.elementsGeneration {
		d.updateDesktopAccessibilityLocked(accessibility)
	}
	d.state.ActiveWindow, d.state.Windows = before.ActiveWindow, before.Windows
	d.lease.AcknowledgeLocked(before.ControlEpoch)
	d.state.ObservationID = fmt.Sprintf("desktop-observation-%d", d.actionID.Add(1))
	result := d.stateLocked()
	if wantsElements {
		result.Elements = snapshotElements
		result.ElementsWindowID = elements.WindowID
		result.ElementsTruncated = elements.Truncated
	}
	d.events.NotifyState()
	return result, nil
}

func (d *HostDesktop) queryDesktopElements(ctx context.Context, query DesktopElementQuery, state v1.DesktopSnapshot) (DesktopAccessibilityResult, error) {
	if !query.WantsElements() {
		return DesktopAccessibilityResult{}, nil
	}
	display, err := findHostDisplay(state.Displays, state.DisplayID)
	if err != nil {
		return DesktopAccessibilityResult{}, err
	}
	return d.a11y.queryElements(ctx, query.WithDefaults(), state.ActiveWindow, state.Windows, display, state.Width, state.Height)
}

type desktopObservation struct {
	v1.DesktopSnapshot
	revision, generation uint64
}

func (d *HostDesktop) desktopObservationFence() desktopObservation {
	d.lease.RLock()
	defer d.lease.RUnlock()
	return desktopObservation{d.stateLocked(), d.displayRevision, d.elementsGeneration}
}

func (d *HostDesktop) staleObservationLocked(elements bool) error {
	if d.captureErr != nil {
		return d.captureErr
	}
	if elements {
		return ErrDesktopElementStale
	}
	return ErrDesktopObservationRequired
}

func (d *HostDesktop) Screenshot(ctx context.Context) ([]byte, error) {
	result, err := d.ScreenshotWithOptions(ctx, DesktopScreenshotOptions{})
	return result.PNG, err
}

// ScreenshotDisplay does not change the selected input display. An observation
// of a different monitor cannot acknowledge the selected display's input fence.
func (d *HostDesktop) ScreenshotDisplay(ctx context.Context, id string) ([]byte, int, int, string, error) {
	result, err := d.ScreenshotWithOptions(ctx, DesktopScreenshotOptions{DisplayID: id})
	return result.PNG, result.Width, result.Height, result.DisplayID, err
}

// ScreenshotWithOptions is decoupled from viewer screencast resolution. Full-display
// captures of the selected monitor acknowledge observationNeeded; cropped region
// zooms never overwrite session frame dimensions or clear the input fence.
func (d *HostDesktop) ScreenshotWithOptions(ctx context.Context, opts DesktopScreenshotOptions) (DesktopScreenshotResult, error) {
	if err := opts.Validate(); err != nil {
		return DesktopScreenshotResult{}, err
	}
	if err := d.observationContext(ctx); err != nil {
		return DesktopScreenshotResult{}, err
	}
	if _, err := d.refreshDesktopTopologyWithCancel(true); err != nil {
		return DesktopScreenshotResult{}, err
	}
	// Take the fence after queued captures have published their results.
	op, done, err := control.Operation(ctx, d.ctx, d.captureGate, control.InheritRequest)
	if err != nil {
		return DesktopScreenshotResult{}, err
	}
	defer done()
	before := d.desktopObservationFence()
	id := opts.DisplayID
	if id == "" {
		id = before.DisplayID
	}
	display, err := findHostDisplay(before.Displays, id)
	if err != nil {
		return DesktopScreenshotResult{}, err
	}
	frame, err := d.captureDesktopScreenshot(op, display, opts)
	if err != nil {
		d.setDesktopUnavailableAtRevision(err, before.revision)
		return DesktopScreenshotResult{}, err
	}
	d.lease.Lock()
	if err := d.observationContext(ctx); err != nil {
		d.lease.Unlock()
		return DesktopScreenshotResult{}, err
	}
	if before.revision != d.displayRevision {
		err := d.staleObservationLocked(false)
		d.lease.Unlock()
		return DesktopScreenshotResult{}, err
	}
	if opts.Region == nil && display.ID == before.DisplayID {
		d.updateDesktopFrameSize(frame.width, frame.height)
		d.lease.AcknowledgeLocked(before.ControlEpoch)
	}
	d.clearDesktopUnavailableLocked()
	d.lease.Unlock()
	d.events.NotifyState()
	var regionCopy *v1.DesktopRect
	if opts.Region != nil {
		region := *opts.Region
		regionCopy = &region
	}
	return DesktopScreenshotResult{
		PNG:           frame.data,
		Width:         frame.width,
		Height:        frame.height,
		DisplayID:     display.ID,
		DisplayWidth:  display.Width,
		DisplayHeight: display.Height,
		ScaleFactor:   display.ScaleFactor,
		Region:        regionCopy,
	}, nil
}

func (d *HostDesktop) captureDesktopScreenshot(ctx context.Context, display v1.DesktopDisplay, opts DesktopScreenshotOptions) (hostDesktopFrame, error) {
	w, h := opts.MaxWidth, opts.MaxHeight
	if w == 0 {
		w = d.maxWidth
	}
	if h == 0 {
		h = d.maxHeight
	}
	if opts.Region == nil {
		return d.driver.capture(ctx, display, w, h, "png", 60, nil)
	}
	physCrop := desktopPhysicalRegion(*opts.Region, display)
	if regionCapturer, ok := d.driver.(hostDesktopRegionCapturer); ok {
		return regionCapturer.captureRegion(ctx, display, &physCrop, w, h, "png", 60, nil)
	}
	full, err := d.driver.capture(ctx, display, w, h, "png", 60, nil)
	if err != nil {
		return hostDesktopFrame{}, err
	}
	return cropDesktopPNG(full.data, *opts.Region, physCrop, w, h)
}

func decodeDesktopPNG(data []byte) (image.Image, bool) {
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, false
	}
	return img, true
}

func cropDesktopPNG(data []byte, region, physCrop v1.DesktopRect, maxW, maxH int) (hostDesktopFrame, error) {
	img, ok := decodeDesktopPNG(data)
	if !ok {
		w, h := hostFrameSize(physCrop.Width, physCrop.Height, maxW, maxH)
		return hostDesktopFrame{data: data, width: w, height: h}, nil
	}
	bounds := img.Bounds()
	srcW, srcH := bounds.Dx(), bounds.Dy()
	if srcW <= 0 || srcH <= 0 {
		return hostDesktopFrame{}, errors.New("desktop screenshot is empty")
	}
	x0 := bounds.Min.X + clampHostInt(int(math.Floor(float64(region.X)*float64(srcW)/1000.0)), 0, srcW-1)
	y0 := bounds.Min.Y + clampHostInt(int(math.Floor(float64(region.Y)*float64(srcH)/1000.0)), 0, srcH-1)
	x1 := bounds.Min.X + clampHostInt(int(math.Ceil(float64(region.X+region.Width)*float64(srcW)/1000.0)), x0-bounds.Min.X+1, srcW)
	y1 := bounds.Min.Y + clampHostInt(int(math.Ceil(float64(region.Y+region.Height)*float64(srcH)/1000.0)), y0-bounds.Min.Y+1, srcH)
	dstW, dstH := max(1, x1-x0), max(1, y1-y0)
	cropped := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	for y := range dstH {
		for x := range dstW {
			cropped.Set(x, y, img.At(x0+x, y0+y))
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, cropped); err != nil {
		return hostDesktopFrame{}, err
	}
	return hostDesktopFrame{data: buf.Bytes(), width: dstW, height: dstH}, nil
}

// Only a fresh successful observation or a live frame may restore capture.
// An unrelated error is never evidence that the desktop was unlocked.
func (d *HostDesktop) setDesktopUnavailableAtRevision(err error, revision uint64) {
	switch {
	case errors.Is(err, ErrDesktopCapturePermissionRequired):
		err = ErrDesktopCapturePermissionRequired
	case errors.Is(err, ErrDesktopLocked):
		err = ErrDesktopLocked
	case errors.Is(err, errDesktopDisplayChanged):
		// The native driver detected a moved or removed display between
		// periodic refreshes. Discard the old image without reporting a lock.
		d.lease.Lock()
		if d.displayRevision == revision && d.ctx.Err() == nil && d.captureErr == nil {
			d.invalidateDisplayLocked(true)
			d.events.NotifyState()
		}
		d.lease.Unlock()
		return
	default:
		return
	}
	d.lease.Lock()
	if d.displayRevision != revision || d.ctx.Err() != nil {
		d.lease.Unlock()
		return
	}
	if errors.Is(d.captureErr, err) {
		// Fence concurrent recovery attempts without repeating notifications.
		d.displayRevision++
		d.castMu.Lock()
		d.castRevision++
		d.castMu.Unlock()
		d.lease.Unlock()
		return
	}
	d.captureErr = err
	d.state.DesktopLocked = true
	d.state.ActiveWindow, d.state.Windows = nil, nil
	d.invalidateDisplayLocked(true)
	d.lease.Unlock()
	d.events.NotifyState()
}

func (d *HostDesktop) clearDesktopUnavailableLocked() bool {
	if d.captureErr == nil {
		return false
	}
	// Fence errors that were already in flight before this recovery. The
	// cast revision advanced on denial, so the first new JPEG stays valid.
	d.displayRevision++
	d.state.DesktopLocked = false
	d.captureErr = nil
	return true
}

// Refreshing metadata never acknowledges the agent's observation requirement.
func (d *HostDesktop) refreshDesktopWindows() {
	d.snapshotMu.RLock()
	defer d.snapshotMu.RUnlock()
	if d.ctx.Err() != nil {
		return
	}
	before := d.desktopObservationFence()
	active, windows, err := d.driver.windows(before.Displays)
	if err != nil {
		d.setDesktopUnavailableAtRevision(err, before.revision)
		return
	}
	accessibility := d.a11y.info()
	d.lease.Lock()
	if before.revision != d.displayRevision || d.captureErr != nil || d.ctx.Err() != nil {
		d.lease.Unlock()
		return
	}
	changed := !sameDesktopWindow(d.state.ActiveWindow, active)
	if before.generation == d.elementsGeneration && d.updateDesktopAccessibilityLocked(accessibility) {
		changed = true
	}
	d.state.ActiveWindow, d.state.Windows = active, windows
	d.lease.Unlock()
	if changed {
		d.events.NotifyState()
	}
}

func sameDesktopWindow(left, right *v1.DesktopWindow) bool {
	if left == nil || right == nil {
		return left == right
	}
	return *left == *right
}
