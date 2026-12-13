package hostdesktop

import (
	"context"
	"sync"
)

type eventSubscription[T any] struct {
	gestures chan T
	state    chan struct{}
}

// Delivery and removal share one lock. Subscribers never run code under it.
type eventHub[T any] struct {
	mu   sync.Mutex
	subs map[*eventSubscription[T]]struct{}
}

func (h *eventHub[T]) subscribe(ctx, lifetime context.Context) (<-chan T, <-chan struct{}) {
	sub := &eventSubscription[T]{gestures: make(chan T, 64), state: make(chan struct{}, 1)}
	h.mu.Lock()
	if h.subs == nil {
		h.subs = make(map[*eventSubscription[T]]struct{})
	}
	h.subs[sub] = struct{}{}
	h.mu.Unlock()
	var closed <-chan struct{}
	if lifetime != nil {
		closed = lifetime.Done()
	}
	go func() {
		select {
		case <-ctx.Done():
		case <-closed:
		}
		h.mu.Lock()
		delete(h.subs, sub)
		close(sub.gestures)
		close(sub.state)
		h.mu.Unlock()
	}()
	return sub.gestures, sub.state
}

func (h *eventHub[T]) notifyState() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.subs {
		select {
		case sub.state <- struct{}{}:
		default: // Readers fetch current state, so one pending notification suffices.
		}
	}
}

func (h *eventHub[T]) publish(gesture T) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.subs {
		offerLatest(sub.gestures, gesture)
	}
}

// Drop the oldest queued value on overflow without waiting on a slow viewer.
func offerLatest[T any](queue chan T, value T) {
	select {
	case queue <- value:
		return
	default:
	}
	select {
	case <-queue:
	default:
	}
	select {
	case queue <- value:
	default:
	}
}
