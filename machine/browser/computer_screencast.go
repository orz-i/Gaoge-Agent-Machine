package browser

import (
	"context"
	"sync"

	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
)

type screencastFrame struct {
	data          []byte
	width, height int
	err           error
}

// Each browser viewer receives a single latest-frame slot.
type screencastHub struct {
	castMu          sync.Mutex
	castSubscribers map[chan screencastFrame]struct{}
	castLast        *screencastFrame
}

func (h *screencastHub) addViewer() (frames chan screencastFrame, first bool) {
	h.castMu.Lock()
	defer h.castMu.Unlock()
	if h.castSubscribers == nil {
		h.castSubscribers = make(map[chan screencastFrame]struct{})
	}
	frames = make(chan screencastFrame, 1)
	first = len(h.castSubscribers) == 0
	h.castSubscribers[frames] = struct{}{}
	if first {
		h.castLast = nil
	}
	if h.castLast != nil {
		frames <- *h.castLast
	}
	return frames, first
}

func (h *screencastHub) removeViewer(frames chan screencastFrame) bool {
	h.castMu.Lock()
	defer h.castMu.Unlock()
	delete(h.castSubscribers, frames)
	return len(h.castSubscribers) == 0
}

func (h *screencastHub) broadcastFrame(frame screencastFrame) {
	h.castMu.Lock()
	defer h.castMu.Unlock()
	h.castLast = &frame
	for viewer := range h.castSubscribers {
		control.OfferLatest(viewer, frame)
	}
}

func consumeFrames(ctx, lifetime context.Context, frames <-chan screencastFrame, onFrame func([]byte, int, int) error) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-lifetime.Done():
			return ErrClosed
		case frame, ok := <-frames:
			if !ok {
				return ErrClosed
			}
			if frame.err != nil {
				return frame.err
			}
			if err := onFrame(frame.data, frame.width, frame.height); err != nil {
				return err
			}
		}
	}
}
