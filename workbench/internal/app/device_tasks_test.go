package app

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestDeviceTasksResetBetweenPublishAndLaunch(t *testing.T) {
	var tasks deviceTasks
	generation, launch := tasks.beginLocked(t.Context(), true)
	if generation == 0 || !tasks.reading {
		t.Fatal("missing generation or read registration")
	}
	tasks.discardReadLocked()
	if !tasks.discard {
		t.Fatal("read was not discarded")
	}
	var disposed atomic.Int32
	tasks.resetTasksLocked(func() { disposed.Add(1) })
	done := make(chan struct{})
	go func() { tasks.workers.Wait(); close(done) }()
	select {
	case <-done:
		t.Fatal("lost worker reserved before publication")
	default:
	}
	launch(func(ctx context.Context) {
		if ctx.Err() == nil {
			t.Error("reset failed to cancel reserved job")
		}
	})
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("reserved job not joined")
	}
	if disposed.Load() != 0 {
		t.Fatal("busy handle was reaped twice")
	}
	next, run := tasks.beginLocked(t.Context(), false)
	if next <= generation {
		t.Fatal("generation reused after reset")
	}
	tasks.discardReadLocked()
	run(func(ctx context.Context) {
		if ctx.Err() != nil {
			t.Error("page hide cancelled a non-read action")
		}
	})
	tasks.workers.Wait()
	tasks.finishedLocked()
	tasks.resetTasksLocked(func() { disposed.Add(1) })
	tasks.workers.Wait()
	if disposed.Load() != 1 {
		t.Fatal("idle handle not reaped exactly once")
	}
}
