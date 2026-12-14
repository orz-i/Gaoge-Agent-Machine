package hostdesktop

import (
	"context"
	"sync"

	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
)

type screencastFrame struct {
	data          []byte
	width, height int
	err           error
	// Desktop captures also identify the monitor and capture settings.
	displayID string
	hash      uint64
	revision  uint64
}

type castBounds struct{ quality, width, height int }

// Each viewer has one latest-frame slot. A nil preference means the producer
// fixes the encoding for its lifetime. Otherwise the largest bounds win.
type screencastHub struct {
	castMu          sync.Mutex
	castSubscribers map[chan screencastFrame]*castBounds
	castLast        *screencastFrame
	bounds          castBounds
	castRevision    uint64
}

func (h *screencastHub) addViewer(pref *castBounds) (frames chan screencastFrame, first bool) {
	h.castMu.Lock()
	defer h.castMu.Unlock()
	if h.castSubscribers == nil {
		h.castSubscribers = make(map[chan screencastFrame]*castBounds)
	}
	frames = make(chan screencastFrame, 1)
	first = len(h.castSubscribers) == 0
	h.castSubscribers[frames] = pref
	if pref != nil {
		h.recomputeBoundsLocked()
	} else if first {
		h.castLast = nil
	}
	if h.castLast != nil {
		frames <- *h.castLast
	}
	return frames, first
}

func (h *screencastHub) removeViewer(frames chan screencastFrame) (last, changed bool) {
	h.castMu.Lock()
	defer h.castMu.Unlock()
	pref := h.castSubscribers[frames]
	delete(h.castSubscribers, frames)
	return len(h.castSubscribers) == 0, pref != nil && h.recomputeBoundsLocked()
}

func (h *screencastHub) recomputeBoundsLocked() bool {
	var bounds castBounds
	for _, pref := range h.castSubscribers {
		bounds.quality = max(bounds.quality, pref.quality)
		bounds.width = max(bounds.width, pref.width)
		bounds.height = max(bounds.height, pref.height)
	}
	if len(h.castSubscribers) == 0 || bounds == h.bounds {
		return false
	}
	h.bounds = bounds
	h.castRevision++
	h.castLast = nil
	return true
}

func (h *screencastHub) broadcastFrame(frame screencastFrame) bool {
	h.castMu.Lock()
	defer h.castMu.Unlock()
	if frame.revision != h.castRevision {
		return false
	}
	h.castLast = &frame
	for viewer := range h.castSubscribers {
		control.OfferLatest(viewer, frame)
	}
	return true
}

func consumeFrames(ctx, lifetime context.Context, frames <-chan screencastFrame, onFrame func([]byte, int, int, string) error) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-lifetime.Done():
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
