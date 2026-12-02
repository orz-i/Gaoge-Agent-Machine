package main

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestIdleTerminalInputCancellation(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer closeTestResource(t, r)
	defer closeTestResource(t, w)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	received := make(chan struct{}, 1)
	go func() { pumpTerminalInput(ctx, r, inputNotice{received}); close(done) }()
	if _, err = w.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-received:
	case <-time.After(time.Second):
		t.Fatal("input pump did not start")
	}
	select {
	case <-done:
		t.Fatal("input pump exited before cancellation")
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("idle input pump did not stop")
	}
}

type inputNotice struct{ received chan struct{} }

func (w inputNotice) Write(p []byte) (int, error) {
	select {
	case w.received <- struct{}{}:
	default:
	}
	return len(p), nil
}
