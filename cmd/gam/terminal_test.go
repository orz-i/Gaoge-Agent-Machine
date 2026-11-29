//go:build darwin || linux

package main

import (
	"context"
	"io"
	"os"
	"testing"
	"time"
)

func TestIdleTerminalInputCancellation(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { pumpTerminalInput(ctx, r, io.Discard); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("idle input pump did not stop")
	}
}
