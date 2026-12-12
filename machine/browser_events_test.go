package machine

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func TestBrowserEventSubscribersAreIndependent(t *testing.T) {
	b, _ := newControlledBrowser(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	slow, _ := b.SubscribeEvents(ctx)
	fast, states := b.SubscribeEvents(ctx)
	for i := range 200 {
		b.emitGesture(v1.BrowserGesture{ActionID: "action", Kind: "click", Phase: "target"})
		select {
		case <-fast:
		case <-time.After(time.Second):
			t.Fatalf("subscriber stalled at %d", i)
		}
	}
	if len(slow) != cap(slow) {
		t.Fatal("slow gesture queue is not bounded")
	}
	if err := b.SetControlOwner("manual"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-states:
	case <-time.After(time.Second):
		t.Fatal("missing state broadcast")
	}
	cancel()
}

func TestBrowserScreencastHubSharesStreamAndDropsStaleFrames(t *testing.T) {
	b, _ := newControlledBrowser(t)
	started, stopped := make(chan struct{}, 4), make(chan struct{}, 4)
	b.execute = func(_ context.Context, actions ...chromedp.Action) error {
		for _, action := range actions {
			switch action.(type) {
			case *page.StartScreencastParams:
				started <- struct{}{}
			case *page.StopScreencastParams:
				stopped <- struct{}{}
			}
		}
		return nil
	}
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	slowEntered, releaseSlow := make(chan struct{}), make(chan struct{})
	var once sync.Once
	defer once.Do(func() { close(releaseSlow) })
	done1, done2 := make(chan error, 1), make(chan error, 1)
	go func() {
		done1 <- b.StartScreencast(ctx1, 60, 1280, 800, func([]byte, int, int) error {
			select {
			case <-slowEntered:
			default:
				close(slowEntered)
			}
			<-releaseSlow
			return nil
		})
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("stream did not start")
	}
	fast := make(chan string, 4)
	go func() {
		done2 <- b.StartScreencast(ctx2, 60, 1280, 800, func(data []byte, _, _ int) error { fast <- string(data); return nil })
	}()
	deadline := time.Now().Add(time.Second)
	for {
		b.castMu.Lock()
		count := len(b.castSubscribers)
		b.castMu.Unlock()
		if count == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("second viewer blocked behind first")
		}
		time.Sleep(time.Millisecond)
	}
	b.broadcastBrowserFrame(browserCastFrame{data: []byte("first"), width: 1280, height: 800})
	select {
	case <-slowEntered:
	case <-time.After(time.Second):
		t.Fatal("slow viewer missing frame")
	}
	select {
	case <-fast:
	case <-time.After(time.Second):
		t.Fatal("fast viewer missing frame")
	}
	for _, value := range []string{"second", "latest"} {
		b.broadcastBrowserFrame(browserCastFrame{data: []byte(value)})
		select {
		case got := <-fast:
			if got != value {
				t.Fatalf("frame=%s", got)
			}
		case <-time.After(time.Second):
			t.Fatal("slow viewer stalled fast viewer")
		}
	}
	// A viewer joining an unchanged page receives the last frame immediately.
	ctx3, cancel3 := context.WithCancel(context.Background())
	defer cancel3()
	joined, done3 := make(chan string, 1), make(chan error, 1)
	go func() {
		done3 <- b.StartScreencast(ctx3, 60, 1280, 800, func(data []byte, _, _ int) error { joined <- string(data); return nil })
	}()
	select {
	case value := <-joined:
		if value != "latest" {
			t.Fatalf("new viewer received %q", value)
		}
	case <-time.After(time.Second):
		t.Fatal("new viewer did not receive the cached frame")
	}
	cancel3()
	select {
	case <-done3:
	case <-time.After(time.Second):
		t.Fatal("new viewer did not unsubscribe")
	}
	b.castMu.Lock()
	for queue := range b.castSubscribers {
		if len(queue) > 1 {
			t.Fatal("frame queue exceeded one")
		}
	}
	b.castMu.Unlock()
	cancel2()
	select {
	case <-done2:
	case <-time.After(time.Second):
		t.Fatal("viewer did not unsubscribe")
	}
	select {
	case <-stopped:
		t.Fatal("stream stopped with a remaining viewer")
	default:
	}
	cancel1()
	once.Do(func() { close(releaseSlow) })
	select {
	case <-done1:
	case <-time.After(2 * time.Second):
		t.Fatal("last viewer did not unsubscribe")
	}
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("last viewer did not stop CDP stream")
	}
	if len(started) != 0 {
		t.Fatal("more than one CDP stream was started")
	}
}
