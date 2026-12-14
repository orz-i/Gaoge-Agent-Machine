package machine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// Signal only after the real first batch has crossed the managed terminal.
type legacyBatchSignal struct {
	containerTerminalTransport
	sent chan struct{}
}

func (s *legacyBatchSignal) WriteFrame(data []byte, deadline time.Duration) error {
	if err := s.containerTerminalTransport.WriteFrame(data, deadline); err != nil {
		return err
	}
	var frame guestTerminalFrame
	var req desktopRequest
	if json.Unmarshal(data, &frame) == nil && frame.Type == "input" && json.Unmarshal(frame.Data, &req) == nil && req.Op == "type" {
		select {
		case s.sent <- struct{}{}:
		default:
		}
	}
	return nil
}

func startLegacyEditor(t *testing.T) (workerGuest, *Desktop, *LegacyGuestControl, <-chan struct{}) {
	t.Helper()
	w := newWorkerGuest(t)
	ctx, cancel := context.WithCancel(w.ctx)
	t.Cleanup(cancel)
	d, err := w.d.StartDesktop(ctx, w.id, DesktopOptions{Width: 640, Height: 480})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeDockerTest(t, d) })
	g, err := NewLegacyGuestControl(ctx, d, "initial", func() bool { return true }, cancel)
	if err != nil {
		t.Fatal(err)
	}
	sent := make(chan struct{}, 1)
	d.term.writeMu.Lock()
	d.term.transport = &legacyBatchSignal{d.term.transport, sent}
	d.term.writeMu.Unlock()
	return w, d, g, sent
}

func TestDockerDesktopLegacyTextTakeover(t *testing.T) {
	w, d, g, sent := startLegacyEditor(t)
	ctx := w.ctx
	text := strings.Repeat("abcd", 1024)
	finished := make(chan error, 1)
	go func() {
		finished <- g.Action(ctx, v1.DesktopAction{Kind: "type", Text: text, ControlToken: "initial"})
	}()
	select {
	case <-sent:
	case err := <-finished:
		t.Fatalf("input ended before the first command: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("missing PTY dispatch")
	}
	start := time.Now()
	manual, err := g.Transfer(ctx, "manual")
	elapsed := time.Since(start)
	if actionErr := <-finished; err != nil || manual.Token == "" || !errors.Is(actionErr, ErrOutcomeUnknown) {
		t.Fatalf("takeover %v, interrupted action %v", err, actionErr)
	}
	if err := g.Action(ctx, v1.DesktopAction{Kind: "key", Key: "enter", ControlToken: "initial"}); !errors.Is(err, ErrDesktopControlDenied) {
		t.Fatalf("old token after manual takeover: %v", err)
	}
	for _, a := range []v1.DesktopAction{{Kind: "type", Text: "manual"}, {Kind: "click", X: 60, Y: 24}} {
		a.ControlToken = manual.Token
		if err := g.Action(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	agent, err := g.Transfer(ctx, "agent")
	if err != nil || agent.Token == "" || agent.Token == manual.Token {
		t.Fatalf("handback: %v", err)
	}
	assertGuestFile(t, w, text[:desktopGuestBatchBytes]+"manual")
	t.Logf("manual token after %s, exact draft contains %d of %d agent bytes and one manual suffix", elapsed, desktopGuestBatchBytes, len(text))
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	w.reclaimed(t)
}

func TestDockerDesktopLegacyManualDisconnect(t *testing.T) {
	w, d, g, sent := startLegacyEditor(t)
	manual, err := g.Transfer(w.ctx, "manual")
	if err != nil {
		t.Fatal(err)
	}
	ctx, disconnect := context.WithCancel(w.ctx)
	defer disconnect()
	text := strings.Repeat("m", 4096)
	input := make(chan error, 1)
	go func() {
		input <- g.Action(ctx, v1.DesktopAction{Kind: "type", Text: text, ControlToken: manual.Token})
	}()
	select {
	case <-sent:
		disconnect()
	case err := <-input:
		t.Fatalf("manual input ended before the first batch: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("manual input did not reach the PTY")
	}
	start := time.Now()
	if err := <-input; !errors.Is(err, ErrOutcomeUnknown) || g.State() != (v1.DesktopControl{Mode: "manual"}) {
		t.Fatalf("manual disconnect did not leave an unclaimed lease: %v", err)
	}
	elapsed := time.Since(start)
	if err := g.Action(w.ctx, v1.DesktopAction{Kind: "key", Key: "enter", ControlToken: manual.Token}); !errors.Is(err, ErrDesktopControlDenied) {
		t.Fatalf("disconnected token still usable: %v", err)
	}
	next, err := g.Transfer(w.ctx, "manual")
	if err != nil || next.Token == "" || next.Token == manual.Token {
		t.Fatalf("reclaim: %v", err)
	}
	if err := g.Action(w.ctx, v1.DesktopAction{Kind: "type", Text: "reclaimed", ControlToken: next.Token}); err != nil {
		t.Fatal(err)
	}
	if err := g.Action(w.ctx, v1.DesktopAction{Kind: "click", X: 60, Y: 24, ControlToken: next.Token}); err != nil {
		t.Fatal(err)
	}
	assertGuestFile(t, w, text[:desktopGuestBatchBytes]+"reclaimed")
	t.Logf("manual disconnect confirmed in %s, saved %d of %d bytes and one reclaimed suffix", elapsed, desktopGuestBatchBytes, len(text))
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	w.reclaimed(t)
}

func TestDockerDesktopLegacyIdleEditorLoss(t *testing.T) {
	for _, fault := range []string{"exit", "stall", "worker", "held-key"} {
		t.Run(fault, func(t *testing.T) { checkLegacyEditorFailure(t, fault) })
	}
}

func checkLegacyEditorFailure(t *testing.T, fault string) {
	t.Helper()
	w := newWorkerGuest(t)
	ctx, cancel := context.WithCancel(w.ctx)
	defer cancel()
	d, err := w.d.StartDesktop(ctx, w.id, DesktopOptions{Width: 640, Height: 480})
	if err != nil {
		t.Fatal(err)
	}
	g, err := NewLegacyGuestControl(ctx, d, "initial", func() bool { return true }, cancel)
	if err != nil {
		t.Fatal(err)
	}
	w.run(t, `from pathlib import Path
import os, signal, subprocess, sys
owned = [p.parent for p in Path('/proc').glob('[0-9]*/comm') if p.read_text().strip() in ('wish', 'wish8.6')]
assert len(owned) == 1, owned
pid = int(owned[0].name)
if sys.argv[1] == 'held-key':
    env = dict(e.split('=', 1) for e in (owned[0] / 'environ').read_text().split(chr(0)) if '=' in e)
    assert env['DISPLAY'].startswith(':') and env['XAUTHORITY'].startswith('/tmp/xvfb-run.')
    subprocess.run(['/usr/bin/xdotool', 'keydown', 'a'], check=True, env=env)
    sys.exit(0)
if sys.argv[1] == 'worker':
    pid = int((owned[0] / 'stat').read_text().rsplit(') ', 1)[1].split()[1])
    assert Path('/proc', str(pid), 'exe').samefile('/usr/local/bin/node')
os.kill(pid, signal.SIGSTOP if sys.argv[1] == 'stall' else signal.SIGKILL)`, fault)
	if fault == "stall" || fault == "held-key" {
		started := time.Now()
		grant, err := g.Transfer(ctx, "manual")
		if !errors.Is(err, ErrDesktopFrozen) || grant.Token != "" || ctx.Err() == nil {
			t.Fatalf("unconfirmed release did not freeze input: %v", err)
		}
		t.Logf("%s, refusal after %s", fault, time.Since(started))
	}
	select {
	case <-g.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not exit after injected failure")
	}
	if g.Live() || g.State().Token != "" {
		t.Fatal("editor exit left the input lease live")
	}
	if grant, err := g.Transfer(ctx, "manual"); err == nil || grant.Token != "" {
		t.Fatalf("takeover of a dead editor: %v", err)
	}
	if err := d.Close(); err == nil {
		t.Fatal("editor loss was reported as graceful close")
	} else if fault == "held-key" && !strings.Contains(err.Error(), "input release unconfirmed") {
		t.Fatalf("missing Tk key release detection: %v", err)
	} else {
		t.Logf("close after %s: %v", fault, err)
	}
	w.reclaimed(t)
	w.run(t, `from pathlib import Path
assert not any(p.read_text().strip() in ('wish', 'wish8.6', 'xdotool') for p in Path('/proc').glob('[0-9]*/comm'))`)
}
