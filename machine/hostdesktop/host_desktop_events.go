package hostdesktop

import (
	"context"
	"errors"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func (d *HostDesktop) SubscribeEvents(ctx context.Context) (<-chan v1.DesktopGesture, <-chan struct{}) {
	return d.subscribe(ctx, d.ctx)
}

func (d *HostDesktop) emitDesktopGesture(gesture v1.DesktopGesture) {
	gesture.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
	d.publish(gesture)
}

type hostDesktopFrame = screencastFrame

// One loop serves all viewers. Each caller has a single drop-oldest frame slot.
func (d *HostDesktop) StartScreencast(ctx context.Context, quality, maxWidth, maxHeight int, onFrame func([]byte, int, int) error) error {
	if onFrame == nil {
		return errors.New("desktop screencast requires a context and callback")
	}
	return d.StartDisplayScreencast(ctx, quality, maxWidth, maxHeight, func(data []byte, width, height int, _ string) error { return onFrame(data, width, height) })
}

// DesktopScreencastControl dynamically updates an active viewer's stream bounds
// without affecting AI observation state or UIA element references.
type DesktopScreencastControl struct {
	Update func(quality, maxWidth, maxHeight int)
}

func (c *DesktopScreencastControl) SetViewport(quality, maxWidth, maxHeight int) {
	if c != nil && c.Update != nil {
		c.Update(quality, maxWidth, maxHeight)
	}
}

// StartDisplayScreencast preserves the captured monitor identity across a
// concurrent display switch, including buffered frames and slow viewers.
func (d *HostDesktop) StartDisplayScreencast(ctx context.Context, quality, maxWidth, maxHeight int, onFrame func([]byte, int, int, string) error) error {
	return d.StartDisplayScreencastWithControl(ctx, quality, maxWidth, maxHeight, nil, onFrame)
}

// StartDisplayScreencastWithControl registers a per-viewer viewport preference
// and invokes onControl once the viewer is attached so callers can negotiate
// stream resolution dynamically while connected.
func (d *HostDesktop) StartDisplayScreencastWithControl(
	ctx context.Context,
	quality, maxWidth, maxHeight int,
	onControl func(*DesktopScreencastControl),
	onFrame func([]byte, int, int, string) error,
) error {
	if onFrame == nil {
		return errors.New("desktop screencast callback is required")
	}
	if err := d.observationContext(ctx); err != nil {
		return err
	}
	pref := normalizeDesktopViewerPref(quality, maxWidth, maxHeight)
	frames, _ := d.addViewer(&pref)
	offerLatest(d.castWake, struct{}{})
	defer func() {
		if _, changed := d.removeViewer(frames); changed {
			offerLatest(d.castWake, struct{}{})
		}
	}()
	if onControl != nil {
		onControl(&DesktopScreencastControl{Update: func(q, w, h int) {
			d.updateDesktopViewerPref(frames, q, w, h)
		}})
	}
	return consumeFrames(ctx, d.ctx, frames, onFrame)
}

func normalizeDesktopViewerPref(quality, width, height int) castBounds {
	if quality == 0 {
		quality = 60
	}
	width, height = hostImageBounds(width, height)
	return castBounds{
		quality: clampHostInt(quality, 40, 85),
		width:   clampHostInt(width, 320, 2560),
		height:  clampHostInt(height, 240, 1440),
	}
}

func (d *HostDesktop) updateDesktopViewerPref(frames chan hostDesktopFrame, quality, width, height int) {
	d.castMu.Lock()
	pref, ok := d.castSubscribers[frames]
	if !ok {
		d.castMu.Unlock()
		return
	}
	if quality != 0 {
		pref.quality = clampHostInt(quality, 40, 85)
	}
	if width != 0 {
		pref.width = clampHostInt(width, 320, 2560)
	}
	if height != 0 {
		pref.height = clampHostInt(height, 240, 1440)
	}
	changed := d.recomputeBoundsLocked()
	d.castMu.Unlock()
	if changed {
		offerLatest(d.castWake, struct{}{})
	}
}

func (d *HostDesktop) captureLoop() {
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	metadata := time.NewTicker(time.Second)
	defer metadata.Stop()
	var previous *hostDesktopFrame
	for {
		select {
		case <-d.ctx.Done():
			return
		case <-ticker.C:
		case <-d.castWake:
		case <-metadata.C:
			d.refreshDesktopTopology()
			d.refreshDesktopWindows()
		}
		d.castMu.Lock()
		viewing := len(d.castSubscribers) > 0
		d.castMu.Unlock()
		if viewing {
			previous = d.captureDesktopFrame(previous)
		}
	}
}

func (d *HostDesktop) captureDesktopFrame(previous *hostDesktopFrame) *hostDesktopFrame {
	state := d.CachedState()
	display, err := findHostDisplay(state.Displays, state.DisplayID)
	if err != nil {
		return nil
	}
	var hash *uint64
	d.castMu.Lock()
	bounds, revision := d.bounds, d.castRevision
	d.castMu.Unlock()
	if previous != nil && previous.displayID == display.ID && previous.revision == revision {
		hash = &previous.hash
	}
	d.captureMu.Lock()
	frame, err := d.driver.capture(display, bounds.width, bounds.height, "jpeg", bounds.quality, hash)
	d.captureMu.Unlock()
	if err != nil {
		d.setDesktopLocked(errors.Is(err, ErrDesktopLocked))
		d.castMu.Lock()
		d.castLast = nil
		d.castMu.Unlock()
		return nil // A locked desktop can recover without disconnecting viewers.
	}
	d.setDesktopLocked(false)
	if len(frame.data) == 0 {
		return previous
	}
	frame.displayID, frame.revision = display.ID, revision
	d.ownerMu.Lock()
	defer d.ownerMu.Unlock()
	if d.state.DisplayID != display.ID || !d.broadcastFrame(frame) {
		return nil
	}
	return &frame
}

func (d *HostDesktop) updateDesktopFrameSize(width, height int) {
	if d.state.Width == width && d.state.Height == height {
		return
	}
	d.state.Width, d.state.Height = width, height
	d.displayRevision++
	d.invalidateDesktopElements()
	d.requireObservationLocked(true)
	d.notifyState()
}
