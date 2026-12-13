package machine

import (
	"context"
	"errors"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

type hostDesktopSubscription struct {
	gestures chan v1.DesktopGesture
	states   chan struct{}
}

func (d *HostDesktop) SubscribeEvents(ctx context.Context) (<-chan v1.DesktopGesture, <-chan struct{}) {
	sub := &hostDesktopSubscription{gestures: make(chan v1.DesktopGesture, 64), states: make(chan struct{}, 1)}
	d.eventMu.Lock()
	if d.events == nil {
		d.events = make(map[*hostDesktopSubscription]struct{})
	}
	d.events[sub] = struct{}{}
	d.eventMu.Unlock()
	go func() {
		select {
		case <-ctx.Done():
		case <-d.ctx.Done():
		}
		d.eventMu.Lock()
		delete(d.events, sub)
		close(sub.gestures)
		close(sub.states)
		d.eventMu.Unlock()
	}()
	return sub.gestures, sub.states
}

func (d *HostDesktop) notifyDesktopState() {
	d.eventMu.Lock()
	defer d.eventMu.Unlock()
	for sub := range d.events {
		offerBrowserValue(sub.states, struct{}{})
	}
}

func (d *HostDesktop) emitDesktopGesture(gesture v1.DesktopGesture) {
	gesture.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
	d.eventMu.Lock()
	defer d.eventMu.Unlock()
	for sub := range d.events {
		offerBrowserValue(sub.gestures, gesture)
	}
}

type hostDesktopFrame struct {
	data          []byte
	width, height int
	hash          uint64
	displayID     string
	err           error
	revision      uint64
}

// One loop serves all viewers. Each caller has a single drop-oldest frame slot.
func (d *HostDesktop) StartScreencast(ctx context.Context, quality, maxWidth, maxHeight int, onFrame func([]byte, int, int) error) error {
	if onFrame == nil {
		return errors.New("desktop screencast requires a context and callback")
	}
	return d.StartDisplayScreencast(ctx, quality, maxWidth, maxHeight, func(data []byte, width, height int, _ string) error { return onFrame(data, width, height) })
}

// StartDisplayScreencast preserves the captured monitor identity across a
// concurrent display switch, including buffered frames and slow viewers.
func (d *HostDesktop) StartDisplayScreencast(ctx context.Context, quality, maxWidth, maxHeight int, onFrame func([]byte, int, int, string) error) error {
	if onFrame == nil {
		return errors.New("desktop screencast callback is required")
	}
	if err := d.observationContext(ctx); err != nil {
		return err
	}
	frames := make(chan hostDesktopFrame, 1)
	d.castMu.Lock()
	if d.viewers == nil {
		d.viewers = make(map[chan hostDesktopFrame]struct{})
	}
	if len(d.viewers) == 0 {
		d.configureDesktopCast(quality, maxWidth, maxHeight)
	}
	d.viewers[frames] = struct{}{}
	if d.castLast != nil {
		offerBrowserValue(frames, *d.castLast)
	}
	d.castMu.Unlock()
	offerBrowserValue(d.castWake, struct{}{})
	defer func() { d.castMu.Lock(); delete(d.viewers, frames); d.castMu.Unlock() }()
	return d.consumeDesktopFrames(ctx, frames, onFrame)
}

func (d *HostDesktop) configureDesktopCast(quality, width, height int) {
	if quality == 0 {
		quality = 60
	}
	quality = clampHostInt(quality, 40, 85)
	width, height = hostImageBounds(width, height)
	width, height = min(width, d.maxWidth), min(height, d.maxHeight)
	if d.castQuality == quality && d.castWidth == width && d.castHeight == height {
		return
	}
	d.castQuality, d.castWidth, d.castHeight = quality, width, height
	d.castRevision++
	d.castLast = nil
}

func (d *HostDesktop) consumeDesktopFrames(ctx context.Context, frames <-chan hostDesktopFrame, onFrame func([]byte, int, int, string) error) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-d.ctx.Done():
			return ErrClosed
		case frame := <-frames:
			if frame.err != nil {
				return frame.err
			}
			if err := onFrame(frame.data, frame.width, frame.height, frame.displayID); err != nil {
				return err
			}
		}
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
			d.refreshDesktopWindows()
		}
		d.castMu.Lock()
		viewing := len(d.viewers) > 0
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
	quality, width, height, revision := d.castQuality, d.castWidth, d.castHeight, d.castRevision
	d.castMu.Unlock()
	if previous != nil && previous.displayID == display.ID && previous.revision == revision {
		hash = &previous.hash
	}
	d.captureMu.Lock()
	frame, err := d.driver.capture(display, width, height, "jpeg", quality, hash)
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
	if d.state.DisplayID != display.ID {
		return nil
	}
	d.castMu.Lock()
	defer d.castMu.Unlock()
	if d.castRevision != revision {
		return nil
	}
	d.updateDesktopFrameSize(frame.width, frame.height)
	d.castLast = &frame
	for viewer := range d.viewers {
		offerBrowserValue(viewer, frame)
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
	d.observationNeeded = true
	if d.activeCancel != nil {
		d.activeCancel()
	}
	d.notifyDesktopState()
}
