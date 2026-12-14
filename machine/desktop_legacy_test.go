package machine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// Keep real frame encoding and the request/reply sequence. The test decides
// when the child process exits and when the keyboard has been released.
type desktopCommandPeer struct {
	containerTerminalTransport
	requests []desktopRequest
	replies  chan desktopLine
	ack      func(desktopRequest) error
}

func newDesktopCommandPeer(t *testing.T) (*Desktop, *desktopCommandPeer) {
	t.Helper()
	d := desktopProtocolSession(t, nil)
	p := &desktopCommandPeer{replies: make(chan desktopLine, 1)}
	d.lines, d.term.transport = p.replies, p
	return d, p
}

func (p *desktopCommandPeer) WriteFrame(data []byte, _ time.Duration) error {
	var frame guestTerminalFrame
	if err := json.Unmarshal(data, &frame); err != nil {
		return err
	}
	var r desktopRequest
	if err := json.Unmarshal(frame.Data, &r); err != nil {
		return err
	}
	if frame.Type != "input" || r.ID != uint64(len(p.requests)+1) {
		return errors.New("invalid PTY frame or request sequence")
	}
	p.requests = append(p.requests, r)
	if p.ack != nil {
		return p.ack(r)
	}
	return nil
}

func (p *desktopCommandPeer) reply(msg desktopMessage) error {
	msg.Type = "result"
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	p.replies <- desktopLine{text: string(data)}
	return nil
}

func TestLegacyGuestTextFrameBoundaries(t *testing.T) {
	d, p := newDesktopCommandPeer(t)
	p.ack = func(r desktopRequest) error { return p.reply(desktopMessage{ID: r.ID, OK: true}) }
	text := strings.Repeat("a", 255) + strings.Repeat("𠮷汉&", 480) + "<"
	for _, invalid := range []string{text + "x", text[:300] + "\x00", text[:256]} {
		if err := d.Type(t.Context(), invalid); err == nil || len(p.requests) != 0 {
			t.Fatal("invalid input sent a prefix")
		}
	}
	if err := d.Type(t.Context(), text); err != nil {
		t.Fatal(err)
	}
	var got strings.Builder
	for _, req := range p.requests {
		if req.Op != "type" || len(req.Text) > desktopGuestBatchBytes || !utf8.ValidString(req.Text) {
			t.Fatalf("unexpected frame %s, %d bytes", req.Op, len(req.Text))
		}
		got.WriteString(req.Text)
	}
	if got.String() != text {
		t.Fatalf("%d-byte message changed across %d batches", len(text), len(p.requests))
	}
}

func TestLegacyGuestDispatchedFailureRetiresTransport(t *testing.T) {
	for _, failure := range []string{"write", "rejected", "reply-lost", "wrong-id", "mixed", "duplicate"} {
		t.Run(failure, func(t *testing.T) {
			d, p := newDesktopCommandPeer(t)
			p.ack = func(r desktopRequest) error {
				switch failure {
				case "write":
					return io.ErrShortWrite
				case "rejected":
					return p.reply(desktopMessage{ID: r.ID, Error: "xdotool timed out"})
				case "reply-lost":
					p.replies <- desktopLine{err: io.EOF}
					return nil
				case "duplicate":
					p.replies <- desktopLine{text: `{"type":"result","id":1,"ok":false,"ok":true}`}
					return nil
				case "mixed":
					return p.reply(desktopMessage{ID: r.ID, OK: true, Error: "partial"})
				default:
					return p.reply(desktopMessage{ID: r.ID + 1, OK: true})
				}
			}
			if err := d.Type(t.Context(), strings.Repeat("q", 300)); !errors.Is(err, ErrOutcomeUnknown) {
				t.Fatalf("dispatched failure: %v", err)
			}
			if err := d.Key(t.Context(), "enter"); !errors.Is(err, ErrClosed) || len(p.requests) != 1 {
				t.Fatalf("uncertain action replayed or followed by input: %v, sends %d", err, len(p.requests))
			}
		})
	}
}

func TestLegacyGuestPolicyCheckedBetweenBatches(t *testing.T) {
	d, p := newDesktopCommandPeer(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	allowed := true
	g, err := NewLegacyGuestControl(ctx, d, "current", func() bool { return allowed }, cancel)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewLegacyGuestControl(ctx, d, "other", func() bool { return true }, cancel); !errors.Is(err, ErrDesktopControlDenied) {
		t.Fatalf("accepted a second lease: %v", err)
	}
	if err := d.Click(ctx, 0, 0); !errors.Is(err, ErrDesktopControlDenied) {
		t.Fatalf("raw input bypassed published controls: %v", err)
	}
	p.ack = func(r desktopRequest) error {
		allowed = false
		return p.reply(desktopMessage{ID: r.ID, OK: true})
	}
	err = g.Action(ctx, v1.DesktopAction{Kind: "type", Text: strings.Repeat("汉", 500), ControlToken: "current"})
	if !errors.Is(err, ErrOutcomeUnknown) || len(p.requests) != 1 || g.State().Token != "" {
		t.Fatalf("policy loss after a prefix: %d sends, %v", len(p.requests), err)
	}
}

func TestLegacyGuestAmbiguousReleaseFreezes(t *testing.T) {
	for _, failure := range []string{"duplicate", "write"} {
		t.Run(failure, func(t *testing.T) { checkUnconfirmedRelease(t, failure) })
	}
}

func checkUnconfirmedRelease(t *testing.T, failure string) {
	t.Helper()
	d, p := newDesktopCommandPeer(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	g, err := NewLegacyGuestControl(ctx, d, "current", func() bool { return true }, cancel)
	if err != nil {
		t.Fatal(err)
	}
	p.ack = func(desktopRequest) error {
		if failure == "write" {
			return io.ErrShortWrite
		}
		p.replies <- desktopLine{text: `{"type":"result","id":1,"ok":true,"stopped":true,"released":false,"released":true}`}
		return nil
	}
	grant, err := g.Transfer(ctx, "manual")
	if !errors.Is(err, ErrDesktopFrozen) || grant.Token != "" || ctx.Err() == nil {
		t.Fatalf("invalid stop receipt granted input: %v", err)
	}
	if err := d.Close(); !errors.Is(err, ErrOutcomeUnknown) || len(p.requests) != 1 {
		t.Fatalf("release error lost or stream reused, close: %v, commands %d", err, len(p.requests))
	}
}

func TestLegacyGuestReclaimWaitsForBothReceipts(t *testing.T) {
	for _, release := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			d, p := newDesktopCommandPeer(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			g, err := NewLegacyGuestControl(ctx, d, "first", func() bool { return true }, cancel)
			if err != nil {
				t.Fatal(err)
			}
			typed, queued := make(chan error, 1), make(chan error, 1)
			go func() {
				typed <- g.Action(ctx, v1.DesktopAction{Kind: "type", Text: strings.Repeat("x", 4096), ControlToken: "first"})
			}()
			synctest.Wait()
			go func() { queued <- g.Action(ctx, v1.DesktopAction{Kind: "key", Key: "enter", ControlToken: "first"}) }()
			synctest.Wait()
			if len(queued) != 0 || len(p.requests) != 1 || p.requests[0].Op != "type" {
				t.Fatal("operation gate did not serialize the pending requests")
			}
			claim := make(chan error, 1)
			go func() { _, err := g.Transfer(ctx, "agent"); claim <- err }()
			synctest.Wait()
			if len(queued) == 0 || !errors.Is(<-queued, ErrDesktopControlDenied) || len(p.requests) != 1 || len(claim) != 0 || g.State().Token != "" {
				t.Fatal("reclaim failed to revoke before waiting for the previous batch")
			}
			if err := p.reply(desktopMessage{ID: 1, OK: true}); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			if !errors.Is(<-typed, ErrOutcomeUnknown) || len(p.requests) != 2 || p.requests[1].Op != "stop" || len(claim) != 0 {
				t.Fatal("reclaim did not wait for release after stopping the old text")
			}
			if err := p.reply(desktopMessage{ID: 2, OK: true, Stopped: true, Released: release}); err != nil {
				t.Fatal(err)
			}
			err = <-claim
			state := g.State()
			if release {
				if err != nil || state.Token == "" || state.Token == "first" || state.Mode != "agent" {
					t.Fatalf("reclaim failed after release: %v", err)
				}
			} else if !errors.Is(err, ErrDesktopFrozen) || state.Token != "" || ctx.Err() == nil {
				t.Fatalf("missing release allowed a new writer: %v", err)
			}
		})
	}
}

func TestLegacyGuestDisconnectedStopDrainsReceipt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d, p := newDesktopCommandPeer(t)
		lifetime, retire := context.WithCancel(t.Context())
		defer retire()
		g, err := NewLegacyGuestControl(lifetime, d, "initial", func() bool { return true }, retire)
		if err != nil {
			t.Fatal(err)
		}
		request, disconnect := context.WithCancel(t.Context())
		defer disconnect()
		result := make(chan error, 1)
		go func() { _, err := g.Transfer(request, "manual"); result <- err }()
		synctest.Wait()
		if len(p.requests) != 1 || p.requests[0].Op != "stop" {
			t.Fatal("stop was not dispatched")
		}
		disconnect()
		synctest.Wait()
		if len(result) == 0 || !errors.Is(<-result, ErrDesktopFrozen) || lifetime.Err() == nil || g.State().Token != "" {
			t.Fatal("disconnected handoff remained live")
		}
		if err := p.reply(desktopMessage{ID: 1, OK: true, Stopped: true, Released: true}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if len(p.replies) != 0 || d.closed || g.State().Token != "" {
			t.Fatal("stop receipt was discarded or granted control after disconnect")
		}
	})
}

func TestLegacyGuestManualDisconnectFencesPendingInput(t *testing.T) {
	for _, confirm := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			d, peer := newDesktopCommandPeer(t)
			life, retire := context.WithCancel(t.Context())
			defer retire()
			g, err := NewLegacyGuestControl(life, d, "initial", func() bool { return true }, retire)
			if err != nil {
				t.Fatal(err)
			}
			peer.ack = func(r desktopRequest) error {
				if r.Op == "type" || r.ID == 3 {
					return nil // delayed batch and release receipts
				}
				return peer.reply(desktopMessage{ID: r.ID, OK: true, Stopped: r.Op == "stop", Released: r.Op == "stop"})
			}
			manual, err := g.Transfer(life, "manual")
			if err != nil {
				t.Fatal(err)
			}
			lateDisconnect := g.ManualDisconnect(manual.Token)
			click := v1.DesktopAction{Kind: "click", ControlToken: manual.Token}
			ctx, disconnect := context.WithCancel(life)
			defer disconnect()
			input, queued := make(chan error, 1), make(chan error, 1)
			go func() {
				input <- g.Action(ctx, v1.DesktopAction{Kind: "type", Text: strings.Repeat("x", 512), ControlToken: manual.Token})
			}()
			synctest.Wait()
			go func() { queued <- g.Action(life, click) }()
			synctest.Wait()
			if len(queued) != 0 || len(peer.requests) != 2 || peer.requests[1].Op != "type" {
				t.Fatal("click did not queue behind a pending batch")
			}
			disconnect()
			synctest.Wait()
			if len(queued) != 1 || !errors.Is(<-queued, ErrDesktopControlDenied) || g.State() != (v1.DesktopControl{Mode: "manual"}) {
				t.Fatal("manual disconnect left a credential or queued click eligible")
			}
			if err := peer.reply(desktopMessage{ID: 2, OK: true}); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			if len(peer.requests) != 3 || peer.requests[2].Op != "stop" || len(input) != 0 {
				t.Fatal("input continued or disconnect skipped the stop barrier")
			}
			if err := peer.reply(desktopMessage{ID: 3, OK: true, Stopped: true, Released: confirm}); err != nil {
				t.Fatal(err)
			}
			if err := <-input; !errors.Is(err, ErrOutcomeUnknown) {
				t.Fatalf("interrupted input: %v", err)
			}
			if err := g.Action(life, click); err == nil || len(peer.requests) != 3 {
				t.Fatal("disconnected credential allowed another dispatch")
			}
			next, err := g.Transfer(life, "manual")
			if !confirm {
				if err == nil || life.Err() == nil || next.Token != "" || len(peer.requests) != 3 {
					t.Fatal("unconfirmed stop allowed reclaim")
				}
				return
			}
			if err != nil || next.Token == "" || next.Token == manual.Token || !errors.Is(lateDisconnect(), ErrDesktopControlDenied) {
				t.Fatalf("manual reclaim after release: %v", err)
			}
			click.ControlToken = next.Token
			if err := g.Action(life, click); err != nil || len(peer.requests) != 5 || peer.requests[4].Op != "click" {
				t.Fatalf("new manual action: %v", err)
			}
		})
	}
}

func TestLegacyGuestCloseRejectsMixedReceiptsOnce(t *testing.T) {
	for _, receipt := range []desktopMessage{{Error: "incomplete"}, {Stopped: true}, {Released: true}, {Data: "chunk"}} {
		d, peer := newDesktopCommandPeer(t)
		d.term.done = make(chan struct{})
		peer.ack = func(req desktopRequest) error {
			defer close(d.term.done) // A clean exit cannot repair contradictory evidence.
			receipt.ID, receipt.OK = req.ID, true
			return peer.reply(receipt)
		}
		first := d.Close()
		if first == nil || !errors.Is(d.Close(), first) || len(peer.requests) != 1 || peer.requests[0].Op != "close" {
			t.Fatalf("mixed receipt %+v: close=%v, sends=%d", receipt, first, len(peer.requests))
		}
	}
}

func TestDesktopStartupFailurePreservesRollback(t *testing.T) {
	for _, stage := range []string{"ready", "revoked"} {
		t.Run(stage, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cause, cleanup := errors.New("invalid binding"), errors.New("terminal cleanup")
			start := func(context.Context, string, Command, TerminalSize) (*ContainerTerminal, error) {
				term := desktopProtocolSession(t, cleanup).term
				output, writer := io.Pipe()
				term.output = output
				return term, writer.Close()
			}
			d, err := startDesktopWorker(ctx, "test", DesktopOptions{}, Command{}, start, func(*Desktop, context.Context) error {
				if stage == "revoked" {
					cancel()
					cause = context.Canceled
					return nil
				}
				return cause
			})
			var rollback *DesktopCleanupError
			if d != nil || !errors.As(err, &rollback) || !errors.Is(err, ErrDesktopOutcomeUnknown) || !errors.Is(err, cause) || !errors.Is(rollback, cleanup) {
				t.Fatalf("lost startup or cleanup error: %v", err)
			}
		})
	}
}
