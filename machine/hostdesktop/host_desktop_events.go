package hostdesktop

import (
	"context"
	"errors"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
)

func (d *HostDesktop) SubscribeEvents(ctx context.Context) (<-chan v1.DesktopGesture, <-chan struct{}) {
	return d.events.Subscribe(ctx, d.ctx)
}

func (d *HostDesktop) emitDesktopGesture(gesture v1.DesktopGesture) {
	gesture.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
	d.events.Publish(gesture)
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
// without affecting agent observation state or accessibility references.
type DesktopScreencastControl struct {
	Update func(quality, maxWidth, maxHeight int)
	// Call inside onFrame. The returned channel closes if the captured
	// display or its availability changes while the viewer buffers the image.
	FrameInvalidated func() <-chan struct{}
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
	d.lease.RLock()
	frames, _ := d.addViewer(&pref)
	d.lease.RUnlock()
	control.OfferLatest(d.castWake, struct{}{})
	defer d.detachDesktopViewer(frames)
	var invalidated <-chan struct{}
	if onControl != nil {
		onControl(&DesktopScreencastControl{
			Update: func(q, w, h int) { d.updateDesktopViewerPref(frames, q, w, h) },
			FrameInvalidated: func() <-chan struct{} {
				d.castMu.Lock()
				defer d.castMu.Unlock()
				return invalidated
			},
		})
	}
	return consumeFrames(ctx, d.ctx, frames, func(data []byte, width, height int, id string) error {
		// The receiver may have dequeued a frame just before invalidation.
		// broadcastFrame shares the same immutable JPEG with all viewers.
		d.castMu.Lock()
		last := d.castLast
		valid := last != nil && len(data) > 0 && len(last.data) == len(data) && &last.data[0] == &data[0]
		invalidated = d.castInvalidated
		d.castMu.Unlock()
		if !valid {
			return nil
		}
		if err := d.observationContext(ctx); err != nil {
			return err
		}
		return onFrame(data, width, height, id)
	})
}

func (d *HostDesktop) detachDesktopViewer(frames chan hostDesktopFrame) {
	// Serialize the last viewer's cache eviction with attachment and broadcast.
	// Access can change while there are no viewers and no active capture.
	d.lease.Lock()
	defer d.lease.Unlock()
	last, changed := d.removeViewer(frames)
	if last {
		d.castMu.Lock()
		d.discardFramesLocked()
		d.castMu.Unlock()
	} else if changed {
		control.OfferLatest(d.castWake, struct{}{})
	}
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
		control.OfferLatest(d.castWake, struct{}{})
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
			d.castMu.Lock()
			d.discardFramesLocked()
			d.castMu.Unlock()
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
	<-d.captureGate
	defer func() { d.captureGate <- struct{}{} }()
	if d.ctx.Err() != nil {
		return nil
	}
	// Read the monitor and cast revision together. A successful concurrent
	// snapshot can recover the same monitor without expiring its first JPEG.
	d.lease.RLock()
	display, err := findHostDisplay(d.state.Displays, d.state.DisplayID)
	stateRevision := d.displayRevision
	d.castMu.Lock()
	viewing := len(d.castSubscribers) != 0
	bounds, revision := d.bounds, d.castRevision
	d.castMu.Unlock()
	d.lease.RUnlock()
	if err != nil || !viewing {
		return nil
	}
	var hash *uint64
	if previous != nil && previous.displayID == display.ID && previous.revision == revision {
		hash = &previous.hash
	}
	frame, err := d.driver.capture(d.ctx, display, bounds.width, bounds.height, "jpeg", bounds.quality, hash)
	if err != nil {
		d.setDesktopUnavailableAtRevision(err, stateRevision)
		d.castMu.Lock()
		if d.castLast != nil && d.castRevision == revision {
			d.discardFramesLocked()
		}
		d.castMu.Unlock()
		return nil // A locked desktop can recover without disconnecting viewers.
	}
	if len(frame.data) == 0 {
		return previous
	}
	frame.displayID, frame.revision = display.ID, revision
	d.lease.Lock()
	defer d.lease.Unlock()
	if d.ctx.Err() != nil || !d.broadcastFrame(frame) {
		return nil
	}
	if d.clearDesktopUnavailableLocked() {
		d.events.NotifyState()
	}
	frame.data = nil // only the hash and capture settings are needed on the next tick
	return &frame
}

func (d *HostDesktop) updateDesktopFrameSize(width, height int) {
	if d.state.Width == width && d.state.Height == height {
		return
	}
	d.state.Width, d.state.Height = width, height
	d.displayRevision++
	d.invalidateDesktopElements()
	d.lease.RequireObservationLocked(true)
	d.events.NotifyState()
}
