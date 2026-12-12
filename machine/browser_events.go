package machine

import (
	"context"
	"encoding/base64"
	"errors"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

type browserEventSubscription struct {
	gestures chan v1.BrowserGesture
	state    chan struct{}
}

// SubscribeEvents gives each viewer independent bounded queues. Slow viewers
// cannot stall input, state transitions, other viewers, or CDP acknowledgements.
func (b *Browser) SubscribeEvents(ctx context.Context) (<-chan v1.BrowserGesture, <-chan struct{}) {
	sub := &browserEventSubscription{gestures: make(chan v1.BrowserGesture, 64), state: make(chan struct{}, 1)}
	b.eventMu.Lock()
	if b.eventSubscribers == nil {
		b.eventSubscribers = make(map[*browserEventSubscription]struct{})
	}
	b.eventSubscribers[sub] = struct{}{}
	b.eventMu.Unlock()
	go func() {
		if b.ctx == nil {
			<-ctx.Done()
		} else {
			select {
			case <-ctx.Done():
			case <-b.ctx.Done():
			}
		}
		b.eventMu.Lock()
		delete(b.eventSubscribers, sub)
		close(sub.gestures)
		close(sub.state)
		b.eventMu.Unlock()
	}()
	return sub.gestures, sub.state
}

func (b *Browser) notifyState() {
	b.eventMu.Lock()
	defer b.eventMu.Unlock()
	for sub := range b.eventSubscribers {
		select {
		case sub.state <- struct{}{}:
		default:
		}
	}
}

func (b *Browser) emitGesture(gesture v1.BrowserGesture) {
	gesture.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
	b.eventMu.Lock()
	defer b.eventMu.Unlock()
	for sub := range b.eventSubscribers {
		offerBrowserValue(sub.gestures, gesture)
	}
}

func offerBrowserValue[T any](queue chan T, value T) {
	select {
	case queue <- value:
	default:
		select {
		case <-queue:
		default:
		}
		select {
		case queue <- value:
		default:
		}
	}
}

type browserCastFrame struct {
	data          []byte
	width, height int
	err           error
}

// StartScreencast subscribes to the single CDP stream. Each callback runs on its
// caller's goroutine and receives only the latest queued frame. The first
// viewer selects the shared encoding bounds until the last viewer disconnects.
func (b *Browser) StartScreencast(ctx context.Context, quality, maxWidth, maxHeight int, onFrame func([]byte, int, int) error) error {
	if ctx == nil || onFrame == nil {
		return errors.New("screencast context and frame handler are required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.ctx == nil || b.ctx.Err() != nil {
		return ErrClosed
	}
	frames := make(chan browserCastFrame, 1)
	b.addScreencastSubscriber(frames, quality, maxWidth, maxHeight)
	defer b.removeScreencastSubscriber(frames)
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-b.ctx.Done():
			return ErrClosed
		case frame := <-frames:
			if frame.err != nil {
				return frame.err
			}
			if err := onFrame(frame.data, frame.width, frame.height); err != nil {
				return err
			}
		}
	}
}

func (b *Browser) addScreencastSubscriber(frames chan browserCastFrame, quality, maxWidth, maxHeight int) {
	b.castLifecycle.Lock()
	b.castMu.Lock()
	if b.castSubscribers == nil {
		b.castSubscribers = make(map[chan browserCastFrame]struct{})
	}
	b.castSubscribers[frames] = struct{}{}
	first := len(b.castSubscribers) == 1
	if first {
		b.castLast = nil
		streamCtx, cancel := context.WithCancel(b.ctx)
		b.castCancel, b.castDone = cancel, make(chan struct{})
		done := b.castDone
		quality, maxWidth, maxHeight = normalizeScreencastBounds(quality, maxWidth, maxHeight)
		go func() {
			defer close(done)
			if err := b.streamScreencast(streamCtx, quality, maxWidth, maxHeight); err != nil && streamCtx.Err() == nil {
				b.broadcastBrowserFrame(browserCastFrame{err: err})
			}
		}()
	} else if b.castLast != nil {
		offerBrowserValue(frames, *b.castLast)
	}
	b.castMu.Unlock()
	b.castLifecycle.Unlock()
}

func (b *Browser) removeScreencastSubscriber(frames chan browserCastFrame) {
	b.castLifecycle.Lock()
	defer b.castLifecycle.Unlock()
	b.castMu.Lock()
	delete(b.castSubscribers, frames)
	last, cancel, done := len(b.castSubscribers) == 0, b.castCancel, b.castDone
	b.castMu.Unlock()
	if last && cancel != nil {
		cancel()
		<-done
	}
}

func normalizeScreencastBounds(quality, maxWidth, maxHeight int) (int, int, int) {
	quality = min(max(quality, 40), 85)
	if maxWidth <= 0 || maxWidth > 2560 {
		maxWidth = 1280
	}
	if maxHeight <= 0 || maxHeight > 1600 {
		maxHeight = 800
	}
	return quality, maxWidth, maxHeight
}

func (b *Browser) broadcastBrowserFrame(frame browserCastFrame) {
	b.castMu.Lock()
	defer b.castMu.Unlock()
	b.castLast = &frame
	for subscriber := range b.castSubscribers {
		offerBrowserValue(subscriber, frame)
	}
}

func (b *Browser) streamScreencast(ctx context.Context, quality, width, height int) error {
	frames := make(chan *page.EventScreencastFrame, 16)
	if b.execute == nil {
		chromedp.ListenTarget(ctx, func(event any) {
			if frame, ok := event.(*page.EventScreencastFrame); ok {
				select {
				case frames <- frame:
				default:
					// Even a discarded frame must be acknowledged. Never wait for
					// a CDP response inside its own event listener.
					go func() { _ = b.ackBrowserFrame(ctx, frame.SessionID) }() //nolint:errcheck // Best effort for a dropped frame; the main stream reports transport failures.
				}
			}
		})
	}
	start := page.StartScreencast().WithFormat(page.ScreencastFormatJpeg).WithQuality(int64(quality)).WithMaxWidth(int64(width)).WithMaxHeight(int64(height)).WithEveryNthFrame(1)
	if err := b.runActions(ctx, start); err != nil {
		return err
	}
	defer func() {
		stopCtx, cancel := context.WithTimeout(b.ctx, time.Second)
		defer cancel()
		_ = b.runActions(stopCtx, page.StopScreencast()) //nolint:errcheck // Stopping after viewer cancellation is bounded best effort; the browser may already be closed.
	}()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case frame := <-frames:
			if err := b.ackBrowserFrame(ctx, frame.SessionID); err != nil {
				return err
			}
			data, err := base64.StdEncoding.DecodeString(frame.Data)
			if err != nil {
				return err
			}
			out := browserCastFrame{data: data}
			if frame.Metadata != nil {
				out.width, out.height = int(frame.Metadata.DeviceWidth), int(frame.Metadata.DeviceHeight)
			}
			b.broadcastBrowserFrame(out)
		}
	}
}

func (b *Browser) ackBrowserFrame(ctx context.Context, sessionID int64) error {
	ackCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	return b.runActions(ackCtx, page.ScreencastFrameAck(sessionID))
}
