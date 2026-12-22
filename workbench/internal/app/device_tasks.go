package app

import (
	"context"
	"sync"
	"time"
)

// deviceTasks is owned under Controller.mu. Device-specific leases and the
// decision whether an action may be cancelled stay with the device adapter.
type deviceTasks struct {
	next             uint64
	cancel           context.CancelFunc
	reading, discard bool
	expiry           *time.Timer
	workers          sync.WaitGroup
}

// Reserve the worker before unlocking/publishing: Close may race publication,
// and Wait must also cover a worker that has not started yet.
func (t *deviceTasks) beginLocked(parent context.Context, read bool) (uint64, func(func(context.Context))) {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	t.cancel = cancel
	t.reading, t.discard = read, false
	t.next++
	t.workers.Add(1)
	return t.next, func(run func(context.Context)) { go func() { defer t.workers.Done(); defer cancel(); run(ctx) }() }
}

func (t *deviceTasks) finishedLocked() { t.cancel, t.reading = nil, false }

func (t *deviceTasks) discardReadLocked() {
	if t.reading {
		t.discard = true
		t.cancel()
	}
}

func (t *deviceTasks) stopExpiryLocked() {
	if t.expiry != nil {
		t.expiry.Stop()
		t.expiry = nil
	}
}

// A busy worker owns the handle and retires it after cancellation. An idle
// handle is disposed asynchronously exactly once by the resetting adapter.
func (t *deviceTasks) resetTasksLocked(dispose func()) {
	t.stopExpiryLocked()
	if t.cancel != nil {
		t.cancel()
	} else if dispose != nil {
		t.workers.Go(dispose)
	}
	t.cancel, t.reading, t.discard = nil, false, false
}
