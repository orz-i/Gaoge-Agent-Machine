package machine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

type desktopWorkerTestTransport struct{ closeErr error }

func (desktopWorkerTestTransport) WriteFrame([]byte, time.Duration) error { return nil }

func (desktopWorkerTestTransport) ReadFrames(*io.PipeWriter) {}

func (t desktopWorkerTestTransport) Close() error { return t.closeErr }

func newDesktopWorkerTestTerminal(t *testing.T, closeErr error) *ContainerTerminal {
	t.Helper()
	output, outputWriter := io.Pipe()
	frames, framesWriter := io.Pipe()
	if err := outputWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := framesWriter.Close(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	close(done)
	return &ContainerTerminal{
		transport: desktopWorkerTestTransport{closeErr: closeErr},
		cancel:    func() {},
		output:    output,
		frames:    frames,
		done:      done,
	}
}

func TestStartDesktopWorkerCancelsTransportWhenTerminalStartFails(t *testing.T) {
	startErr := errors.New("terminal start failed")
	var transportCtx context.Context
	pty, err := startDesktopWorker(t.Context(), "machine", Command{Args: []string{"worker"}}, func(ctx context.Context, _ string, _ Command, _ TerminalSize) (*ContainerTerminal, error) {
		transportCtx = ctx
		return nil, startErr
	}, func(*desktopPTY, context.Context) error {
		t.Fatal("readiness ran after terminal startup failed")
		return nil
	})
	if pty != nil || !errors.Is(err, startErr) || transportCtx == nil || !errors.Is(transportCtx.Err(), context.Canceled) {
		t.Fatalf("startup result = %v, %v, transport context = %v", pty, err, transportCtx)
	}
}

func TestStartDesktopWorkerRollsBackReadinessAndCleanupFailures(t *testing.T) {
	readyErr := errors.New("worker readiness failed")
	cleanupErr := errors.New("terminal cleanup failed")
	terminal := newDesktopWorkerTestTerminal(t, cleanupErr)
	pty, err := startDesktopWorker(t.Context(), "machine", Command{Args: []string{"worker"}}, func(context.Context, string, Command, TerminalSize) (*ContainerTerminal, error) {
		return terminal, nil
	}, func(*desktopPTY, context.Context) error {
		return readyErr
	})
	var cleanup *DesktopCleanupError
	if pty != nil || !errors.Is(err, readyErr) || !errors.Is(err, cleanupErr) || !errors.As(err, &cleanup) {
		t.Fatalf("startup did not preserve readiness and cleanup errors: pty=%v err=%v", pty, err)
	}
}

func TestStartDesktopWorkerRollsBackWhenParentExpiresAtReady(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	terminal := newDesktopWorkerTestTerminal(t, nil)
	pty, err := startDesktopWorker(ctx, "machine", Command{Args: []string{"worker"}}, func(context.Context, string, Command, TerminalSize) (*ContainerTerminal, error) {
		return terminal, nil
	}, func(*desktopPTY, context.Context) error {
		cancel()
		return nil
	})
	if pty != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("expired startup returned pty=%v err=%v", pty, err)
	}
}

func TestStartDesktopWorkerReturnsReadyPTY(t *testing.T) {
	terminal := newDesktopWorkerTestTerminal(t, nil)
	pty, err := startDesktopWorker(t.Context(), "machine", Command{Args: []string{"worker"}}, func(context.Context, string, Command, TerminalSize) (*ContainerTerminal, error) {
		return terminal, nil
	}, func(*desktopPTY, context.Context) error { return nil })
	if err != nil || pty == nil {
		t.Fatalf("ready startup returned pty=%v err=%v", pty, err)
	}
	if err := pty.finishLocked(nil); err != nil {
		t.Fatalf("close ready PTY: %v", err)
	}
}

func TestGuestDesktopInputBoundsAndKeyAllowlist(t *testing.T) {
	for name, value := range map[string]string{
		"empty": "", "ascii": "hello", "multibyte at limit": strings.Repeat("界", desktopMaxTextBytes/3),
	} {
		if err := validateDesktopText(value); err != nil {
			t.Errorf("valid %s text rejected: %v", name, err)
		}
	}
	if text := strings.Repeat("界", desktopMaxTextBytes/3+1); validateDesktopText(text) == nil {
		t.Fatal("oversized UTF-8 text accepted")
	}
	for name, value := range map[string]string{
		"invalid UTF-8": string([]byte{0xff}), "nul": "draft\x00text",
	} {
		if err := validateDesktopText(value); err == nil {
			t.Errorf("%s text accepted", name)
		}
	}
	for input, want := range map[string]string{
		"enter": "Return", "F12": "F12", "space": "space", "a": "a", "Z": "Z", "7": "7",
	} {
		if got, err := normalizeDesktopKey(input); err != nil || got != want {
			t.Errorf("normalizeDesktopKey(%q) = %q, %v", input, got, err)
		}
	}
	for _, input := range []string{"", "ctrl+c", "é", "f13"} {
		if _, err := normalizeDesktopKey(input); err == nil {
			t.Errorf("unsafe key %q accepted", input)
		}
	}
}

func TestGuestDesktopRejectsUnavailableSnapshotAndCommands(t *testing.T) {
	driver := &guestDesktop{}
	if _, err := driver.Snapshot(t.Context(), v1.DesktopElementQuery{}); !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Fatalf("unadvertised guest snapshot returned %v", err)
	}
	called := false
	dispatch := func(batch func() error) error {
		called = true
		return batch()
	}
	click := v1.DesktopStrictAction{Kind: "click", Button: "left", CoordSpace: "frame", X: new(1), Y: new(1)}
	if _, err := driver.Execute(t.Context(), click, nil); !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Fatalf("action without dispatcher returned %v", err)
	}
	driver.binding.Bound.Actions = []v1.DesktopActionSpec{{Kind: "key", Key: "escape"}}
	if _, err := driver.Execute(t.Context(), click, dispatch); !errors.Is(err, v1.ErrCapabilityUnavailable) || called {
		t.Fatalf("unadvertised action reached dispatcher: called=%t err=%v", called, err)
	}
	driver.binding.Bound.Actions = []v1.DesktopActionSpec{{Kind: "type"}}
	if _, err := driver.Execute(t.Context(), v1.DesktopStrictAction{Kind: "type"}, dispatch); err == nil || called {
		t.Fatalf("missing text reached dispatcher: called=%t err=%v", called, err)
	}
	invalid := string([]byte{0xff})
	if _, err := driver.Execute(t.Context(), v1.DesktopStrictAction{Kind: "type", Text: &invalid}, dispatch); err == nil || called {
		t.Fatalf("invalid UTF-8 reached dispatcher: called=%t err=%v", called, err)
	}
}

func TestDesktopPTYWaitGuestExitRequiresCleanEOF(t *testing.T) {
	clean := &desktopPTY{term: newDesktopWorkerTestTerminal(t, nil), lines: make(chan desktopLine, 1)}
	clean.lines <- desktopLine{err: io.EOF}
	if err := clean.waitGuestExit(t.Context(), 1, nil); err != nil {
		t.Fatalf("clean private display exit: %v", err)
	}

	data, err := json.Marshal(guestReply{Type: "result", ID: 1, Op: "close", OK: true, Stopped: true, Released: true})
	if err != nil {
		t.Fatal(err)
	}
	unexpected := &desktopPTY{term: newDesktopWorkerTestTerminal(t, nil), lines: make(chan desktopLine, 1)}
	unexpected.lines <- desktopLine{text: string(data)}
	if err := unexpected.waitGuestExit(t.Context(), 1, nil); err == nil {
		t.Fatal("unexpected reply after close receipt accepted")
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	canceled := &desktopPTY{term: newDesktopWorkerTestTerminal(t, nil), lines: make(chan desktopLine)}
	if err := canceled.waitGuestExit(ctx, 1, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled close drain returned %v", err)
	}
}
