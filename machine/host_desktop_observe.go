package machine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

type DesktopScreenshotOptions struct {
	DisplayID string
	MaxWidth  int             // optional 0 or 320..3840; 0 uses session maxWidth (1280)
	MaxHeight int             // optional 0 or 240..2160; 0 uses session maxHeight (800)
	Region    *v1.DesktopRect // optional normalized 0..1000 crop on target display
}

type DesktopScreenshotResult struct {
	PNG           []byte
	Width         int
	Height        int
	DisplayID     string
	DisplayWidth  int
	DisplayHeight int
	ScaleFactor   float64
	Region        *v1.DesktopRect
}

func (o DesktopScreenshotOptions) Validate() error {
	if o.MaxWidth != 0 && (o.MaxWidth < 320 || o.MaxWidth > 3840) {
		return errors.New("desktop screenshot maxWidth must be 0 or 320..3840")
	}
	if o.MaxHeight != 0 && (o.MaxHeight < 240 || o.MaxHeight > 2160) {
		return errors.New("desktop screenshot maxHeight must be 0 or 240..2160")
	}
	if o.Region != nil {
		r := o.Region
		if r.X < 0 || r.Y < 0 || r.Width <= 0 || r.Height <= 0 || r.X+r.Width > 1000 || r.Y+r.Height > 1000 {
			return errors.New("desktop screenshot region must be inside 0..1000 with positive size")
		}
	}
	return nil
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
	return d.refreshDesktopTopologyWithCancel(true)
}

func (d *HostDesktop) refreshDesktopTopologyWithCancel(cancelActive bool) bool {
	displays, err := d.driver.displays()
	if err != nil {
		if errors.Is(err, ErrDesktopLocked) {
			d.setDesktopLocked(true)
		}
		return false
	}
	if len(displays) == 0 {
		return false
	}
	d.ownerMu.Lock()
	if sameDesktopDisplays(d.state.Displays, displays) {
		d.ownerMu.Unlock()
		return false
	}
	d.state.Displays = displays
	selected, findErr := findHostDisplay(displays, d.state.DisplayID)
	if findErr != nil {
		selected = displays[0]
		d.state.DisplayID = selected.ID
	}
	d.state.Width, d.state.Height = hostFrameSize(selected.Width, selected.Height, d.maxWidth, d.maxHeight)
	d.displayRevision++
	d.invalidateDesktopElements()
	d.observationNeeded = true
	if cancelActive && d.activeCancel != nil {
		d.activeCancel()
	}
	d.castMu.Lock()
	d.castLast = nil
	d.castRevision++
	d.castMu.Unlock()
	d.ownerMu.Unlock()
	d.notifyDesktopState()
	offerBrowserValue(d.castWake, struct{}{})
	return true
}

func (d *HostDesktop) selectDesktopDisplay(ctx context.Context, owner, id string, epoch, revision uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	refreshed := d.refreshDesktopTopologyWithCancel(false)
	d.ownerMu.Lock()
	expectedRevision := revision
	if refreshed {
		expectedRevision++
	}
	if err := d.checkDesktopOwner(owner, owner == "agent" && !refreshed); err != nil {
		d.ownerMu.Unlock()
		return err
	}
	if epoch != d.controlEpoch || d.displayRevision != expectedRevision {
		d.ownerMu.Unlock()
		return ErrDesktopObservationRequired
	}
	if err := ctx.Err(); err != nil {
		d.ownerMu.Unlock()
		return err
	}
	display, err := findHostDisplay(d.state.Displays, id)
	if err != nil {
		d.ownerMu.Unlock()
		return err
	}
	d.state.DisplayID = display.ID
	d.state.Width, d.state.Height = hostFrameSize(display.Width, display.Height, d.maxWidth, d.maxHeight)
	d.displayRevision++
	d.invalidateDesktopElements()
	d.observationNeeded = true
	d.castMu.Lock()
	d.castLast = nil
	d.castRevision++
	d.castMu.Unlock()
	d.ownerMu.Unlock()
	d.notifyDesktopState()
	offerBrowserValue(d.castWake, struct{}{})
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
	d.refreshDesktopTopology()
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
	d.refreshDesktopTopology()
	before, revision := d.desktopObservationFence()
	id := opts.DisplayID
	if id == "" {
		id = before.DisplayID
	}
	display, err := findHostDisplay(before.Displays, id)
	if err != nil {
		return DesktopScreenshotResult{}, err
	}
	frame, err := d.captureDesktopScreenshot(display, opts)
	if err != nil {
		d.setDesktopLocked(errors.Is(err, ErrDesktopLocked))
		return DesktopScreenshotResult{}, err
	}
	if err := d.observationContext(ctx); err != nil {
		return DesktopScreenshotResult{}, err
	}
	d.ownerMu.Lock()
	if opts.Region == nil && display.ID == before.DisplayID && revision == d.displayRevision {
		d.updateDesktopFrameSize(frame.width, frame.height)
		d.acknowledgeDesktopObservation(before, d.displayRevision)
	}
	d.state.DesktopLocked = false
	d.ownerMu.Unlock()
	d.notifyDesktopState()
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

func (d *HostDesktop) captureDesktopScreenshot(display v1.DesktopDisplay, opts DesktopScreenshotOptions) (hostDesktopFrame, error) {
	w, h := opts.MaxWidth, opts.MaxHeight
	if w == 0 {
		w = d.maxWidth
	}
	if h == 0 {
		h = d.maxHeight
	}
	d.captureMu.Lock()
	defer d.captureMu.Unlock()
	if opts.Region == nil {
		return d.driver.capture(display, w, h, "png", 60, nil)
	}
	physCrop := desktopPhysicalRegion(*opts.Region, display)
	if regionCapturer, ok := d.driver.(hostDesktopRegionCapturer); ok {
		return regionCapturer.captureRegion(display, &physCrop, w, h, "png", 60, nil)
	}
	full, err := d.driver.capture(display, w, h, "png", 60, nil)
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
