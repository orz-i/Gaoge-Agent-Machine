package server

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

type expiringDesktop struct {
	*mockDesktopController
	expire chan struct{}
}

func (d *expiringDesktop) StartDisplayScreencastWithControl(ctx context.Context, q, w, h int, attach func(*machine.DesktopScreencastControl), frame func([]byte, int, int, string) error) error {
	attach(&machine.DesktopScreencastControl{FrameInvalidated: func() <-chan struct{} { return d.expire }})
	return d.mockDesktopController.StartDisplayScreencastWithControl(ctx, q, w, h, nil, frame)
}

func TestDesktopSocketDropsRevokedFrames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := &expiringDesktop{newMockDesktop(), make(chan struct{})}
		conn := newMemoryPreviewConn(t)
		ws := &computerWS{ctx: conn.ctx, cancel: conn.cancel, conn: conn}
		flow := &desktopSocketFlow{paused: true}
		done := make(chan error, 1)
		go func() { done <- streamDesktopSocket(ws, &computerSession{desktop: host}, host, flow) }()
		synctest.Wait()
		// A lock and recovery can both happen between two writer ticks.
		close(host.expire)
		host.expire = make(chan struct{})
		flow.update("resume")
		time.Sleep(30 * time.Millisecond)
		synctest.Wait()
		if len(conn.output) != 0 {
			t.Fatal("resumed a frame from before revocation")
		}
		host.mu.Lock()
		host.state.DesktopLocked = true
		host.mu.Unlock()
		host.frames <- []byte("locked")
		synctest.Wait()
		if len(conn.output) != 0 {
			t.Fatal("sent frame while locked")
		}
		host.mu.Lock()
		host.state.DesktopLocked = false
		host.state.ObservationNeeded = true
		host.mu.Unlock()
		host.frames <- []byte("fresh")
		synctest.Wait()
		if got := readBrowserMessageType(t, conn, "frame"); got["data"] != "ZnJlc2g=" || got["observationNeeded"] != true {
			t.Fatalf("unexpected first frame after recovery: %v", got)
		}
		host.frames <- []byte("pending")
		synctest.Wait()
		close(host.expire)
		flow.update("ack")
		time.Sleep(30 * time.Millisecond)
		synctest.Wait()
		if len(conn.output) != 0 {
			t.Fatal("ack released a revoked frame")
		}
		conn.cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	})
}
