package machine

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	_ "image/png"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/client"
)

func desktopProtocolSession(t *testing.T, cleanupErr error, messages ...desktopMessage) *Desktop {
	t.Helper()
	lines := make(chan desktopLine, len(messages))
	for _, message := range messages {
		data, err := json.Marshal(message)
		if err != nil {
			t.Fatal(err)
		}
		lines <- desktopLine{text: string(data)}
	}
	close(lines)
	// A completed transport may still have buffered desktop responses. Its
	// cached close error must survive a later protocol failure and abort.
	term := &ContainerTerminal{closeErr: cleanupErr}
	if len(messages) != 0 {
		term.done = make(chan struct{})
		close(term.done)
	}
	term.closeOnce.Do(func() {})
	return &Desktop{
		term: term, lifetime: context.Background(), cancelTransport: func() {},
		legacy: newLegacyGuestGate(),
		width:  640, height: 480, lines: lines, stopRead: make(chan struct{}),
	}
}

func TestDesktopScreenshotProtocol(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\nscreen")
	chunk := desktopMessage{Type: "chunk", ID: 1, Data: base64.StdEncoding.EncodeToString(png)}
	cleanupErr := errors.New("transport cleanup failed")
	for _, tt := range []struct {
		name     string
		messages []desktopMessage
		wantErr  string
		aborted  bool
	}{
		{"PNG", []desktopMessage{chunk, {Type: "done", ID: 1}}, "", false},
		{"guest rejection", []desktopMessage{{Type: "result", ID: 1, Error: "capture failed"}}, "capture failed", false},
		{"wrong ID", []desktopMessage{{Type: "done", ID: 2}}, "request ID mismatch", true},
		{"fatal", []desktopMessage{{Type: "fatal", Error: "worker failed"}}, "worker failed", true},
		{"out of order", []desktopMessage{{Type: "chunk", ID: 1, Chunk: 1}}, "out of order", true},
		{"invalid base64", []desktopMessage{{Type: "chunk", ID: 1, Data: "!"}}, "invalid or oversized", true},
		{"empty image", []desktopMessage{{Type: "done", ID: 1}}, "not a PNG", false},
		{"unexpected response", []desktopMessage{{Type: "ready", ID: 1}}, "unexpected", true},
		{"lost response", nil, "EOF", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := desktopProtocolSession(t, cleanupErr, tt.messages...)
			image, err := s.readScreenshotLocked(context.Background(), 1)
			if tt.wantErr == "" {
				if err != nil || !bytes.Equal(image, png) {
					t.Fatalf("screenshot: %q %v", image, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.wantErr) || image != nil {
				t.Fatalf("screenshot error: %q %v", image, err)
			}
			if s.closed != tt.aborted || errors.Is(err, cleanupErr) != tt.aborted || errors.Is(err, ErrOutcomeUnknown) != tt.aborted {
				t.Fatalf("protocol cleanup/outcome: closed=%t err=%v", s.closed, err)
			}
		})
	}
	if _, err := appendDesktopChunk(make([]byte, desktopMaxPNGBytes), 0, desktopMessage{Data: "YQ=="}); err == nil {
		t.Fatal("accepted an oversized screenshot")
	}
}

func TestDesktopCancellationBeforeAndAfterDispatch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cleanupErr := errors.New("transport cleanup failed")
	s := desktopProtocolSession(t, cleanupErr)
	if _, err := s.Screenshot(ctx); !errors.Is(err, context.Canceled) || errors.Is(err, ErrOutcomeUnknown) || s.closed {
		t.Fatalf("undispatched screenshot changed the session: %v", err)
	}
	if err := s.Click(ctx, 0, 0); !errors.Is(err, context.Canceled) || errors.Is(err, ErrOutcomeUnknown) || s.closed {
		t.Fatalf("undispatched click changed the session: %v", err)
	}
	// Once a request has been sent, cancellation cannot establish whether it
	// ran. Abort the transport, retain cleanup errors, and never retry it.
	// Keep the response pending: a closed channel would race cancellation
	// with EOF, and either result is valid when both are ready.
	pending := make(chan desktopLine)
	s.lines = pending
	defer close(pending)
	if _, err := s.readScreenshotLocked(ctx, 1); !errors.Is(err, context.Canceled) || !errors.Is(err, ErrOutcomeUnknown) || !errors.Is(err, cleanupErr) || !s.closed {
		t.Fatalf("dispatched screenshot cancellation: closed=%t err=%v", s.closed, err)
	}
}

func TestDesktopWaitResultValidatesOneResponse(t *testing.T) {
	for _, tt := range []struct {
		name    string
		message desktopMessage
		wantErr string
	}{
		{"result", desktopMessage{Type: "result", ID: 1, OK: true}, ""},
		{"fatal", desktopMessage{Type: "fatal", Error: "worker failed"}, "worker failed"},
		{"wrong ID", desktopMessage{Type: "result", ID: 2, OK: true}, "request ID mismatch"},
		{"unexpected type", desktopMessage{Type: "chunk", ID: 1}, "unexpected desktop protocol response"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := desktopProtocolSession(t, nil, tt.message, desktopMessage{Type: "result", ID: 1, OK: true})
			msg, err := s.waitResult(context.Background(), 1)
			if tt.wantErr == "" {
				if err != nil || !msg.OK {
					t.Fatalf("result: %+v %v", msg, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("accepted an invalid response: %+v %v", msg, err)
			}
			if len(s.lines) != 1 {
				t.Fatal("consumed a second response after the first was invalid")
			}
		})
	}
}

func TestDesktopValidation(t *testing.T) {
	if got, err := normalizeDesktopOptions(DesktopOptions{}); err != nil || got != (DesktopOptions{Width: desktopDefaultWidth, Height: desktopDefaultHeight}) {
		t.Fatalf("default options: %+v %v", got, err)
	}
	for _, options := range []DesktopOptions{{Width: 200, Height: 480}, {Width: 640, Height: 0}, {Width: 2000, Height: 1080}} {
		if _, err := normalizeDesktopOptions(options); err == nil {
			t.Fatalf("accepted invalid options: %+v", options)
		}
	}
	for _, key := range []string{"enter", "Return", "left", "f12", "a", "9"} {
		if _, err := normalizeDesktopKey(key); err != nil {
			t.Errorf("rejected allowed key %q: %v", key, err)
		}
	}
	for _, key := range []string{"ctrl+a", "", "--help", "a+b", "spacebar"} {
		if _, err := normalizeDesktopKey(key); err == nil {
			t.Errorf("accepted invalid key %q", key)
		}
	}
	if err := validateDesktopText("hello 世界"); err != nil {
		t.Fatal(err)
	}
	if err := validateDesktopText(string(bytes.Repeat([]byte("x"), desktopMaxTextBytes+1))); err == nil {
		t.Fatal("accepted oversized text")
	}
	if err := validateDesktopText("bad\x00text"); err == nil {
		t.Fatal("accepted NUL text")
	}
	// The largest valid text must fit even after JSON expands every byte.
	text := strings.Repeat("<", desktopMaxTextBytes)
	data, err := json.Marshal(desktopRequest{ID: 1, Op: "type", Text: text})
	if err != nil || len(data) > desktopRequestLimit {
		t.Fatalf("valid escaped input exceeds frame limit: %d %v", len(data), err)
	}
}

// Opt in with an image built by scripts/build-desktop.sh. The test owns only
// the workspace and container it creates and exercises a private graphical editor.
func TestDockerDesktopFixture(t *testing.T) {
	imageName := os.Getenv("GAM_DOCKER_DESKTOP_IMAGE")
	if imageName == "" {
		t.Skip("set GAM_DOCKER_DESKTOP_IMAGE to run the private desktop fixture")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	d, err := OpenDocker(os.Getenv("GAM_DOCKER_HOST"))
	if err != nil {
		t.Fatal(err)
	}
	defer closeDockerTest(t, d)
	workspace, err := d.CreateWorkspace(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 15*time.Second)
		defer stop()
		if err := d.RemoveWorkspace(cleanup, workspace); err != nil {
			t.Error(err)
		}
	})
	machine, err := d.Create(ctx, ContainerConfig{Image: imageName, Workspace: workspace})
	if machine.ID != "" {
		t.Cleanup(func() {
			cleanup, stop := context.WithTimeout(context.Background(), 15*time.Second)
			defer stop()
			_, err := d.client.ContainerRemove(cleanup, machine.ID, client.ContainerRemoveOptions{Force: true})
			if err != nil {
				t.Error(err)
			}
		})
	}
	if err != nil {
		t.Fatal(err)
	}
	if !machine.Desktop {
		t.Fatal("desktop guest did not advertise desktop capability")
	}
	if err := d.Start(ctx, machine.ID); err != nil {
		t.Fatal(err)
	}
	desktop, err := d.StartDesktop(ctx, machine.ID, DesktopOptions{Width: 640, Height: 480})
	if err != nil {
		t.Fatal(err)
	}
	defer closeDockerTest(t, desktop)
	before, err := desktop.Screenshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := desktop.Click(ctx, 80, 80); err != nil {
		t.Fatal(err)
	}
	if err := desktop.Type(ctx, "GAM desktop fixture"); err != nil {
		t.Fatal(err)
	}
	if err := desktop.Key(ctx, "enter"); err != nil {
		t.Fatal(err)
	}
	if err := desktop.Click(ctx, 60, 24); err != nil {
		t.Fatal(err)
	}
	// The editor saves only its own private temporary draft. Verify actual
	// delivery inside the test-owned container, not just xdotool success.
	deadline := time.Now().Add(5 * time.Second)
	for {
		var got bytes.Buffer
		r, e := d.Run(ctx, machine.ID, Command{Args: []string{"/bin/sh", "-c", "for f in /tmp/gam-desktop-*/note.txt; do if test -f \"$f\"; then cat \"$f\"; exit; fi; done; exit 1"}}, Streams{Stdout: &got})
		if e == nil && r.ExitCode != nil && *r.ExitCode == 0 && got.String() == "GAM desktop fixture\n" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("private editor did not receive input: %q %+v %v", got.String(), r, e)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := desktop.Click(ctx, 0, 0); err != nil {
		t.Fatalf("valid zero coordinates: %v", err)
	}
	if err := desktop.Click(ctx, 80, 80); err != nil {
		t.Fatal(err)
	}
	if err := desktop.Type(ctx, ""); err != nil {
		t.Fatalf("empty text: %v", err)
	}
	// Escaping expands this input beyond the old 8192-byte control limit.
	if err := desktop.Type(ctx, strings.Repeat("<", 1400)); err != nil {
		t.Fatalf("valid escaped text: %v", err)
	}
	if err := desktop.Click(ctx, 640, 0); err == nil {
		t.Fatal("accepted out-of-bounds click")
	}
	if err := desktop.Key(ctx, "ctrl+c"); err == nil {
		t.Fatal("accepted non-allowlisted key")
	}
	png, err := desktop.Screenshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(before, png) {
		t.Fatal("screenshot unchanged after input")
	}
	decoded, format, err := image.Decode(bytes.NewReader(png))
	if err != nil || format != "png" {
		t.Fatalf("decode screenshot: format=%q err=%v", format, err)
	}
	if bounds := decoded.Bounds(); bounds.Dx() != 640 || bounds.Dy() != 480 {
		t.Fatalf("screenshot dimensions: %v", bounds)
	}
	first := decoded.At(0, 0)
	var varied bool
	for y := 0; y < decoded.Bounds().Dy() && !varied; y += 7 {
		for x := 0; x < decoded.Bounds().Dx(); x += 7 {
			if decoded.At(x, y) != first {
				varied = true
				break
			}
		}
	}
	if !varied {
		t.Fatal("desktop fixture screenshot is uniformly blank")
	}
	if err := desktop.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := desktop.Screenshot(ctx); !errors.Is(err, ErrClosed) {
		t.Fatalf("screenshot after close: %v", err)
	}
	// Verify the private display and editor are no longer running and its
	// own scratch directory has been reclaimed.
	r, err := d.Run(ctx, machine.ID, Command{Args: []string{"/bin/sh", "-c", "for f in /proc/[0-9]*/comm; do read n < \"$f\" 2>/dev/null || continue; case \"$n\" in Xvfb|wish|wish8.6) exit 1;; esac; done; for d in /tmp/gam-desktop-*; do test ! -d \"$d\" || exit 2; done"}}, Streams{})
	if err != nil || r.ExitCode == nil || *r.ExitCode != 0 {
		t.Fatalf("desktop resources not reclaimed: %+v %v", r, err)
	}
}
