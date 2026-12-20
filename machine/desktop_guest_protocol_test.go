package machine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/desktop/desktoptest"
)

// Exercise the real terminal framer, supervisor and session. Only the peer
// and Docker inspection are replaced. No OS commands run in these tests.
type guestPeer struct {
	t       *testing.T
	image   []byte
	options StrictDesktopOptions
	edit    func(guestRequest, *guestReply)
	inspect func(context.Context, string) (desktopRun, error)
	exit    ProcessResult
	onClose func(*json.Encoder) error
	inputs  atomic.Int32
	checks  atomic.Int32
	stops   atomic.Int32
}

func newGuestPeer(t *testing.T) *guestPeer {
	t.Helper()
	offers := emptyGuestDiscovery()
	offers.Capabilities = append(offers.Capabilities, guestProfile(guestTkEditor))
	opts := guestOptions(scopeTestID, offers, guestTkEditor)
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, opts.Request.Width, opts.Request.Height))); err != nil {
		t.Fatal(err)
	}
	return &guestPeer{
		t: t, image: buf.Bytes(), options: opts,
		inspect: func(context.Context, string) (desktopRun, error) { return desktopRun{instance: "run"}, nil },
	}
}

func (p *guestPeer) launch() (*guestDesktop, error) {
	d := &guestDesktop{instance: "run", inspect: p.inspect}
	d.binding.MachineID = scopeTestID
	err := d.launch(p.t.Context(), p.options.Request, func(ctx context.Context, id string, cmd Command, size TerminalSize) (*ContainerTerminal, error) {
		input, in := io.Pipe()
		out, output := io.Pipe()
		finished := make(chan error, 1)
		go func() {
			err := p.serve(json.NewDecoder(input), json.NewEncoder(output))
			finished <- errors.Join(err, input.Close(), output.Close())
		}()
		p.t.Cleanup(func() {
			select {
			case err := <-finished:
				if err != nil {
					p.t.Error(err)
				}
			case <-time.After(time.Second):
				p.t.Error("guest worker leaked")
			}
		})
		return startContainerTerminalWithTransport(ctx, &pipeTerminalTransport{inW: in, outR: out}, cmd, size)
	})
	return d, err
}

func (p *guestPeer) open() guestControl {
	p.t.Helper()
	d, err := p.launch()
	if err != nil {
		p.t.Fatal(err)
	}
	s, state, err := NewStrictDesktopSession(p.t.Context(), p.options, d)
	if err != nil {
		p.t.Fatal(err)
	}
	return guestControl{s, state}
}

func (p *guestPeer) ready(start guestTerminalFrame) (guestReply, error) {
	if start.Type != "start" || start.Command == nil || len(start.Command.Args) != 11 {
		return guestReply{}, errors.New("invalid desktop startup")
	}
	args := start.Command.Args
	if !slices.Equal(args[:6], []string{
		"/usr/bin/env", "-i", "PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8",
		"/usr/local/bin/node", "-e",
	}) ||
		args[6] != desktopGuestWorker || !slices.Equal(args[7:10], []string{"640", "480", guestTkEditor}) || !guestHash.MatchString(args[len(args)-1]) {
		return guestReply{}, errors.New("unexpected desktop argv")
	}
	evidence := guestEvidence{
		guestIdentity: guestIdentity{
			AppID: guestTkEditor, AppVersion: "8.6.13", WorkerVersion: "xvfb-1", Nonce: args[len(args)-1],
			PID: 16, Start: 13, WorkerPID: 13, WorkerStart: 10, ManagerPID: 14, ManagerStart: 11, ServerPID: 15, ServerStart: 12,
			Display: ":99", Input: strings.Repeat("1", 64), Root: 1, Window: 12, Width: 640, Height: 480,
		},
		Active: 12, Focus: 10, Widget: 11, Revision: 2, W: 640, H: 480,
	}
	view, err := evidence.stamp()
	return guestReply{Type: "ready", Evidence: evidence, View: view}, err
}

func (p *guestPeer) emit(out *json.Encoder, req guestRequest, r guestReply) error {
	if p.edit != nil {
		p.edit(req, &r)
	}
	if r.Type == "disconnect" {
		return io.EOF
	}
	if r.Type == "no reply" {
		return nil
	}
	duplicate := r.Type == "duplicate"
	if duplicate {
		r.Type = "result"
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if duplicate {
		data = append([]byte(`{"released":false,`), data[1:]...)
	}
	return out.Encode(guestTerminalFrame{Type: "output", Data: append(data, '\n')})
}

func (p *guestPeer) serve(in *json.Decoder, out *json.Encoder) error {
	var f guestTerminalFrame
	if err := in.Decode(&f); err != nil {
		return err
	}
	ready, err := p.ready(f)
	if err != nil {
		return err
	}
	if err := p.emit(out, guestRequest{}, ready); err != nil {
		return err
	}
	var last uint64
	for {
		var frame guestTerminalFrame
		if err := in.Decode(&frame); err != nil {
			return err
		}
		switch frame.Type {
		case "heartbeat":
			continue
		case "close":
			return out.Encode(guestTerminalFrame{Type: "exit", Result: &ProcessResult{ExitCode: -1, Cancelled: true}})
		case "input":
		default:
			return fmt.Errorf("unexpected terminal frame %q", frame.Type)
		}
		var req guestRequest
		if err := v1.DecodeDesktopJSON(frame.Data, &req); err != nil {
			return err
		}
		if req.ID <= last || req.Nonce != ready.Evidence.Nonce {
			return fmt.Errorf("invalid identity for %s", req.Op)
		}
		last = req.ID
		r := guestReply{Type: "result", ID: last, Op: req.Op, OK: true, Stopped: true, Released: true, View: ready.View, Evidence: ready.Evidence}
		switch req.Op {
		case "check":
			if req.Target != "" {
				p.checks.Add(1)
			}
		case "screenshot":
			chunk := guestReply{Type: "chunk", ID: last, Chunk: new(0), Data: base64.StdEncoding.EncodeToString(p.image)}
			if err := p.emit(out, req, chunk); err != nil {
				return err
			}
			r.Type, r.Bytes, r.SHA256 = "done", len(p.image), fmt.Sprintf("%x", sha256.Sum256(p.image))
		case "type":
			if req.Text == nil || !utf8.ValidString(*req.Text) || len(*req.Text) > 256 || req.View != ready.View {
				return errors.New("invalid text batch")
			}
			p.inputs.Add(1)
			r.Verified = *req.Text != ""
		case "stop":
			p.stops.Add(1)
		case "close":
			r.Reclaimed = true
		case "click", "key":
		default:
			return fmt.Errorf("unknown operation %s", req.Op)
		}
		if err := p.emit(out, req, r); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if req.Op == "close" {
			if p.onClose != nil {
				return p.onClose(out)
			}
			return out.Encode(guestTerminalFrame{Type: "exit", Result: &p.exit})
		}
	}
}

func TestGuestDesktopSessionContract(t *testing.T) {
	sample := desktoptest.Sample{Action: guestType(strings.Repeat("👋中", 132))}
	p := newGuestPeer(t)
	c := p.open()
	c.act(t, v1.DesktopStrictAction{Kind: "key", Key: "enter"}, "unverified")
	desktoptest.Run(t, c.s, c.state, sample)
	if p.inputs.Load() != 8 || p.checks.Load() < p.inputs.Load() || p.stops.Load() < 3 {
		t.Fatalf("batches %d, target checks %d, stops %d", p.inputs.Load(), p.checks.Load(), p.stops.Load())
	}
	t.Run("interrupted", func(t *testing.T) {
		p := newGuestPeer(t)
		d, err := p.launch()
		if err != nil {
			t.Fatal(err)
		}
		desktoptest.RunInterrupted(t, p.options, d, sample)
		if p.inputs.Load() != 1 || p.stops.Load() != 1 {
			t.Fatalf("sent %d, stop ACKs %d", p.inputs.Load(), p.stops.Load())
		}
	})
}

func TestGuestDesktopBindingVerifiesAdvertisedTargets(t *testing.T) {
	p := newGuestPeer(t)
	driver, err := p.launch()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := driver.Close(); err != nil {
			t.Errorf("close guest desktop: %v", err)
		}
	}()
	click := v1.DesktopActionSpec{Kind: "click", CoordSpace: "frame", Button: "left"}
	if _, err := driver.Binding(t.Context(), StrictDesktopTarget{Action: click, Ref: "native"}); !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Fatalf("native reference was accepted: %v", err)
	}
	key := v1.DesktopActionSpec{Kind: "key", Key: "enter"}
	if binding, err := driver.Binding(t.Context(), StrictDesktopTarget{Action: key}); err != nil || binding.View == "" {
		t.Fatalf("keyboard target was not verified: binding=%+v err=%v", binding, err)
	}
	if binding, err := driver.Binding(t.Context(), StrictDesktopTarget{Action: click, X: 10, Y: 12}); err != nil || binding.View == "" {
		t.Fatalf("pixel target was not verified: binding=%+v err=%v", binding, err)
	}
}

func TestGuestDesktopBindingRejection(t *testing.T) {
	for name, edit := range map[string]func(*guestReply){
		"startup error":              func(r *guestReply) { r.Type, r.Error = "fatal", "failed" },
		"other editor":               func(r *guestReply) { r.Evidence.AppID = guestIDLEEditor },
		"wrong launch":               func(r *guestReply) { r.Evidence.Nonce = "" },
		"mismatched view hash":       func(r *guestReply) { r.View = strings.Repeat("f", 64) },
		"absent application version": func(r *guestReply) { r.Evidence.AppVersion = "" },
		"wrong editor version":       func(r *guestReply) { r.Evidence.AppVersion = "3.11.2" },
		"remote X server":            func(r *guestReply) { r.Evidence.Display = "server:99" },
		"reused process":             func(r *guestReply) { r.Evidence.PID = r.Evidence.ServerPID },
		"missing display manager":    func(r *guestReply) { r.Evidence.ManagerPID = 0 },
		"display before manager":     func(r *guestReply) { r.Evidence.ServerStart = r.Evidence.ManagerStart - 1 },
		"missing start":              func(r *guestReply) { r.Evidence.Start = 0 },
		"missing input domain":       func(r *guestReply) { r.Evidence.Input = "" },
		"no focus":                   func(r *guestReply) { r.Evidence.Focus = 0 },
		"wrong geometry":             func(r *guestReply) { r.Evidence.W-- },
	} {
		t.Run(name, func(t *testing.T) {
			p := newGuestPeer(t)
			p.edit = func(_ guestRequest, r *guestReply) {
				edit(r)
				if name != "mismatched view hash" {
					// A self-consistent stamp must not mask a bad identity.
					view, err := r.Evidence.stamp()
					if err != nil {
						t.Error(err)
					}
					r.View = view
				}
			}
			if d, err := p.launch(); err == nil {
				t.Fatalf("started with invalid evidence: %v", d.Close())
			}
		})
	}
}

func TestGuestDesktopDisposition(t *testing.T) {
	for name, edit := range map[string]func(*guestReply){
		"disconnect":        func(r *guestReply) { r.Type = "disconnect" },
		"wrong ID":          func(r *guestReply) { r.ID++ },
		"wrong operation":   func(r *guestReply) { r.Op = "stop" },
		"wrong nonce":       func(r *guestReply) { r.Evidence.Nonce = strings.Repeat("0", 64) },
		"window replaced":   func(r *guestReply) { r.Evidence.Window++ },
		"editor restarted":  func(r *guestReply) { r.Evidence.Start++ },
		"worker restarted":  func(r *guestReply) { r.Evidence.WorkerStart++ },
		"manager restarted": func(r *guestReply) { r.Evidence.ManagerStart++ },
		"early reclamation": func(r *guestReply) { r.Reclaimed = true },
		"Xvfb restarted":    func(r *guestReply) { r.Evidence.ServerStart++ },
		"input domain lost": func(r *guestReply) { r.Evidence.Input = strings.Repeat("4", 64) },
		"unexpected view":   func(r *guestReply) { r.View = strings.Repeat("3", 64) },
		"mixed reply":       func(r *guestReply) { r.Nonce = "other launch" },
		"fatal":             func(r *guestReply) { r.Type, r.Error = "fatal", "worker stalled" },
		"duplicate field":   func(r *guestReply) { r.Type = "duplicate" },
		"not released":      func(r *guestReply) { r.Released = false },
		"not stopped":       func(r *guestReply) { r.Stopped = false },
	} {
		t.Run(name, func(t *testing.T) {
			p := newGuestPeer(t)
			p.edit = func(req guestRequest, r *guestReply) {
				if req.Op == "type" {
					edit(r)
				}
			}
			c := p.open()
			a, _ := c.observe(t, guestType(strings.Repeat("甲", 500)))
			r, err := c.s.Action(t.Context(), a)
			if r.OK || !errors.Is(err, ErrDesktopOutcomeUnknown) || errors.Is(err, ErrDesktopNotDelivered) {
				t.Fatalf("uncertain input outcome: %+v %v", r, err)
			}
			awaitGuestLoss(t, c.s)
			if err := c.s.Close(); err == nil || p.inputs.Load() != 1 || c.s.Current(a.ObservationID) {
				t.Fatalf("invalidated batch replayed or cleanup error hidden: inputs=%d, close=%v", p.inputs.Load(), err)
			}
		})
	}
}

func TestGuestDesktopUnexpectedDialog(t *testing.T) {
	for _, x := range []int{60, 180} {
		t.Run(fmt.Sprintf("click_%d", x), func(t *testing.T) {
			p := newGuestPeer(t)
			p.edit = func(req guestRequest, r *guestReply) {
				if req.Op != "click" {
					return
				}
				e := &r.Evidence
				e.Active, e.Focus, e.Widget = 20, 21, 22
				e.X, e.Y, e.W, e.H = 176, 176, 288, 128
				e.Revision++
				view, err := e.stamp()
				if err != nil {
					t.Error(err)
				}
				r.View = view
				if x == 180 {
					// About is eligible, but the claimed view belongs to another revision.
					e.Revision++
				}
			}
			c := p.open()
			a, _ := c.observe(t, guestClick(x, 24))
			if _, err := c.s.Action(t.Context(), a); !errors.Is(err, ErrDesktopOutcomeUnknown) || !errors.Is(err, ErrDesktopEvidenceLost) {
				t.Fatalf("accepted unexpected window transition: %v", err)
			}
			awaitGuestLoss(t, c.s)
			if err := c.s.Close(); !errors.Is(err, ErrDesktopEvidenceLost) {
				t.Fatalf("lost window error: %v", err)
			}
		})
	}
}

func TestGuestDesktopAllowsOnlyExpectedDialogTransitionsAndReadback(t *testing.T) {
	p := newGuestPeer(t)
	nonce := strings.Repeat("a", 64)
	command := desktopWorkerCommand(desktopOptions{width: 640, height: 480}, guestTkEditor, nonce)
	ready, err := p.ready(guestTerminalFrame{Type: "start", Command: &command})
	if err != nil {
		t.Fatal(err)
	}
	main := ready.Evidence
	dialog := main
	dialog.Active, dialog.Focus, dialog.Widget = 20, 21, 22
	dialog.X, dialog.Y, dialog.W, dialog.H = 176, 176, 288, 128
	dialog.Revision++

	driver := &guestDesktop{initial: main, current: main}
	aboutX, aboutY := 140, 16
	if !driver.validTransition(guestRequest{Op: "click", X: &aboutX, Y: &aboutY}, dialog) {
		t.Fatal("the editor's About button did not admit its own dialog")
	}
	driver.current = dialog
	main.Revision = dialog.Revision + 1
	if !driver.validTransition(guestRequest{Op: "key", Key: "Escape"}, main) {
		t.Fatal("Escape did not admit a return to the editor")
	}
	if driver.validTransition(guestRequest{Op: "key", Key: "a"}, main) {
		t.Fatal("an unrelated key admitted a window transition")
	}
	outsideX, outsideY := 20, 20
	if driver.validTransition(guestRequest{Op: "click", X: &outsideX, Y: &outsideY}, dialog) {
		t.Fatal("a click outside About admitted a dialog")
	}

	driver.current = ready.Evidence
	for name, request := range map[string]guestRequest{
		"typed text":  {Op: "type", Text: new("draft")},
		"save button": {Op: "click", X: new(10), Y: new(10)},
		"empty text":  {Op: "type", Text: new("")},
		"other click": {Op: "click", X: new(300), Y: new(300)},
		"key":         {Op: "key", Key: "Return"},
	} {
		want := name == "typed text" || name == "save button"
		if got := driver.canVerify(request); got != want {
			t.Errorf("canVerify(%s) = %t, want %t", name, got, want)
		}
	}
}

func TestGuestDesktopInvalidFrame(t *testing.T) {
	for _, fault := range []string{"length", "checksum", "chunk number", "chunk error", "focus", "target after frame"} {
		t.Run(fault, func(t *testing.T) {
			p := newGuestPeer(t)
			var captured bool
			p.edit = func(req guestRequest, r *guestReply) {
				switch {
				case fault == "chunk number" && r.Type == "chunk":
					r.Chunk = new(1)
				case fault == "chunk error" && r.Type == "chunk":
					r.Lost, r.Error = true, "lost display"
				case fault == "target after frame" && captured && req.Op == "check":
					r.Evidence.Focus++
				case r.Type == "done":
					captured = true
					switch fault {
					case "checksum":
						r.SHA256 = strings.Repeat("0", 64)
					case "length":
						r.Bytes--
					case "focus":
						r.Evidence.Focus++
					}
				}
			}
			c := p.open()
			r, err := c.s.Screenshot(t.Context(), c.state.Control.Token, v1.DesktopScreenshotOptions{})
			if !errors.Is(err, ErrDesktopEvidenceLost) || len(r.PNG) > 0 || r.ObservationID != "" {
				t.Fatalf("published invalid screenshot: %d bytes, %v", len(r.PNG), err)
			}
			awaitGuestLoss(t, c.s)
			if err := c.s.Close(); err == nil {
				t.Fatal("lost terminal protocol error")
			}
		})
	}
}

func TestGuestDesktopBatchReadback(t *testing.T) {
	p := newGuestPeer(t)
	var got strings.Builder
	p.edit = func(req guestRequest, r *guestReply) {
		if req.Op == "type" {
			got.WriteString(*req.Text)
			r.Verified = p.inputs.Load() != 2
		}
	}
	c := p.open()
	text := strings.Repeat("<", 255) + strings.Repeat("世界👋", 384) + "!"
	c.act(t, guestType(text), "unverified")
	if err := c.s.Close(); err != nil {
		t.Fatal(err)
	}
	if got.String() != text || p.checks.Load() < p.inputs.Load() {
		t.Fatalf("wrong UTF-8 split or missing batch fence: bytes=%d, checks=%d, batches=%d", got.Len(), p.checks.Load(), p.inputs.Load())
	}
}

func TestGuestDesktopInterruptedEvidence(t *testing.T) {
	for _, mode := range []string{"revoke", "restart"} {
		t.Run(mode, func(t *testing.T) {
			p := newGuestPeer(t)
			denied := errors.New("authorization revoked")
			p.options.Reauthorize = func(ctx context.Context) error {
				if mode == "revoke" && p.inputs.Load() > 0 {
					return denied
				}
				return ctx.Err()
			}
			p.inspect = func(context.Context, string) (desktopRun, error) {
				if mode == "restart" && p.inputs.Load() > 0 {
					return desktopRun{instance: "other"}, nil
				}
				return desktopRun{instance: "run"}, nil
			}
			c := p.open()
			a, _ := c.observe(t, guestType(strings.Repeat("字", 900)))
			if _, err := c.s.Action(t.Context(), a); !errors.Is(err, ErrDesktopOutcomeUnknown) || !errors.Is(err, ErrDesktopEvidenceLost) || errors.Is(err, ErrDesktopNotDelivered) {
				t.Fatalf("in-flight revocation: %v", err)
			}
			awaitGuestLoss(t, c.s)
			if err := c.s.Close(); err != nil || p.inputs.Load() != 1 || p.stops.Load() != 1 {
				t.Fatalf("inputs=%d, stops=%d, cleanup=%v", p.inputs.Load(), p.stops.Load(), err)
			}
		})
	}
}

func TestGuestDesktopStopFailure(t *testing.T) {
	p := newGuestPeer(t)
	p.edit = func(req guestRequest, r *guestReply) {
		if req.Op == "stop" {
			r.Released = false
		}
	}
	c := p.open()
	a, _ := c.observe(t, guestType("new"))
	r, err := c.s.Control(t.Context(), v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1}, true)
	if r.Token != "" || !errors.Is(err, ErrDesktopOutcomeUnknown) || !errors.Is(err, ErrDesktopFrozen) {
		t.Fatalf("missing release ACK issued a grant: %v", err)
	}
	awaitGuestLoss(t, c.s)
	if err := c.s.Close(); err == nil || p.stops.Load() != 1 || c.s.Current(a.ObservationID) {
		t.Fatalf("missing release error: stops=%d close=%v", p.stops.Load(), err)
	}
}

func TestGuestDesktopCancelledStop(t *testing.T) {
	p := newGuestPeer(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p.edit = func(req guestRequest, r *guestReply) {
		if req.Op == "stop" {
			r.Type = "no reply"
			cancel()
		}
	}
	c := p.open()
	grant, err := c.s.Control(ctx, v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1}, true)
	if grant.Token != "" || !errors.Is(err, ErrDesktopOutcomeUnknown) || !errors.Is(err, ErrDesktopFrozen) {
		t.Fatalf("control interrupted during STOP: %v", err)
	}
	awaitGuestLoss(t, c.s)
	if err := c.s.Close(); !errors.Is(err, context.Canceled) || p.stops.Load() != 1 {
		t.Fatalf("lost interrupted STOP or replayed: stops=%d, close=%v", p.stops.Load(), err)
	}
}

func TestGuestDesktopCloseFailure(t *testing.T) {
	p := newGuestPeer(t)
	p.exit.ExitCode = 12
	c := p.open()
	closed := make(chan error, 2)
	for range 2 {
		go func() { closed <- c.s.Close() }()
	}
	for range 2 {
		if err := <-closed; err == nil || !strings.Contains(err.Error(), "status 12") {
			t.Fatalf("failed worker exit was lost: %v", err)
		}
	}
}

func TestGuestDesktopExitWithoutCloseReceipt(t *testing.T) {
	p := newGuestPeer(t)
	p.edit = func(req guestRequest, r *guestReply) {
		if req.Op == "close" {
			r.Type = "no reply"
		}
	}
	c := p.open()
	if err := c.s.Close(); !errors.Is(err, io.EOF) {
		t.Fatalf("zero exit hid missing close receipt: %v", err)
	}
}

func TestGuestDesktopExitBeforeReclamation(t *testing.T) {
	p := newGuestPeer(t)
	p.edit = func(_ guestRequest, r *guestReply) { r.Reclaimed = false }
	c := p.open()
	if err := c.s.Close(); err == nil {
		t.Fatal("accepted editor acknowledgment and zero exit without display reclamation")
	}
}

func TestGuestDesktopCloseRequiresCleanExit(t *testing.T) {
	for _, tc := range []struct {
		name, exit, want string
	}{
		{"missing exit code", `{"cancelled":false}`, "incomplete guest exit"},
		{"missing cancellation state", `{"exit_code":0}`, "incomplete guest exit"},
		{"cancelled", `{"exit_code":0,"cancelled":true}`, "cancelled=true"},
		{"signal", `{"exit_code":0,"signal":"KILL","cancelled":false}`, "signal=KILL"},
		{"worker error after close", `{"exit_code":0,"cancelled":false}`, "could not remove editor profile"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newGuestPeer(t)
			p.onClose = func(out *json.Encoder) error {
				if tc.name == "worker error after close" {
					if err := p.emit(out, guestRequest{}, guestReply{Type: "fatal", Error: tc.want}); err != nil {
						return err
					}
				}
				return out.Encode(json.RawMessage(`{"type":"exit","result":` + tc.exit + `}`))
			}
			c := p.open()
			if err := c.s.Close(); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("lost abnormal exit: %v", err)
			}
		})
	}
}

func TestGuestDesktopHandoffWaitsForAcknowledgements(t *testing.T) {
	p := newGuestPeer(t)
	input, release := make(chan struct{}), make(chan struct{})
	allowInput, allowRelease := make(chan struct{}), make(chan struct{})
	p.edit = func(req guestRequest, r *guestReply) {
		var wait chan struct{}
		switch {
		case req.Op == "type" && p.inputs.Load() == 1:
			close(input)
			wait = allowInput
		case req.Op == "stop" && p.stops.Load() == 1:
			close(release)
			wait = allowRelease
		default:
			return
		}
		select {
		case <-wait:
		case <-time.After(2 * time.Second):
			r.Released = false
		}
	}
	// A notification while the edit is blocked means the control lease has
	// been revoked. Waiting for that event avoids a scheduling-dependent test.
	revoked := make(chan struct{}, 1)
	p.options.Notify = func() {
		if p.inputs.Load() != 0 {
			select {
			case revoked <- struct{}{}:
			default:
			}
		}
	}
	c := p.open()
	t.Cleanup(func() { closeDockerTest(t, c.s) })
	a, _ := c.observe(t, guestType(strings.Repeat("中文ab", 512)))
	finished := make(chan error, 1)
	go func() {
		_, err := c.s.Action(t.Context(), a)
		finished <- err
	}()
	select {
	case <-input:
	case err := <-finished:
		t.Fatalf("never reached guest: %v", err)
	}
	granted := make(chan error, 1)
	go func() {
		r, err := c.s.Control(t.Context(), v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1}, true)
		if err == nil && (r.Token == "" || r.ControlEpoch != 2) {
			err = errors.New("invalid manual grant")
		}
		granted <- err
	}()
	for _, stage := range []struct {
		ready, unblock chan struct{}
	}{{revoked, allowInput}, {release, allowRelease}} {
		select {
		case <-stage.ready:
		case err := <-granted:
			t.Fatalf("grant returned before release: %v", err)
		case <-time.After(time.Second):
			t.Fatal("takeover blocked on lease or missing stop")
		}
		if info := c.s.Info(); info.ControlEpoch != 1 || info.ControlOwner != "agent" || !info.ObservationNeeded || c.s.Current(a.ObservationID) {
			t.Fatal("premature transfer or active old observation during handoff")
		}
		select {
		case err := <-finished:
			t.Fatalf("released action gate before the stop ACK: %v", err)
		case err := <-granted:
			t.Fatalf("issued grant before the stop ACK: %v", err)
		default:
		}
		close(stage.unblock)
	}
	if err := <-finished; !errors.Is(err, ErrDesktopOutcomeUnknown) {
		t.Fatalf("premature action success: %v", err)
	}
	if err := <-granted; err != nil || p.inputs.Load() != 1 || p.stops.Load() != 1 {
		t.Fatalf("handoff: %v inputs=%d stops=%d", err, p.inputs.Load(), p.stops.Load())
	}
}

func TestGuestDesktopForcedCloseDuringBatch(t *testing.T) {
	p := newGuestPeer(t)
	input := make(chan struct{})
	p.edit = func(req guestRequest, r *guestReply) {
		if req.Op == "type" {
			close(input)
			r.Type = "no reply"
		}
	}
	d, err := p.launch()
	if err != nil {
		t.Fatal(err)
	}
	s, state, err := NewStrictDesktopSession(t.Context(), p.options, d)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := (guestControl{s, state}).observe(t, guestType(strings.Repeat("x", 1024)))
	result := make(chan error, 1)
	go func() {
		_, err := s.Action(t.Context(), a)
		result <- err
	}()
	select {
	case <-input:
	case err := <-result:
		t.Fatalf("never reached guest: %v", err)
	}
	start := time.Now()
	if err := d.Close(); !errors.Is(err, ErrDesktopOutcomeUnknown) || time.Since(start) > time.Second {
		t.Fatalf("forced close failed to interrupt terminal read: %v", err)
	}
	if err := <-result; !errors.Is(err, ErrDesktopOutcomeUnknown) || errors.Is(err, ErrDesktopNotDelivered) {
		t.Fatalf("lost batch outcome: %v", err)
	}
	if err := s.Close(); !errors.Is(err, ErrDesktopOutcomeUnknown) || p.inputs.Load() != 1 {
		t.Fatalf("lost teardown error or replayed: %v", err)
	}
}
