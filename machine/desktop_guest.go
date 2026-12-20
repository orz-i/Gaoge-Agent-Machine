package machine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// The strict guest driver owns its PTY, operation gate, control lease,
// cancellation and reauthorization loop for one session.
type guestDesktop struct {
	pty      *desktopPTY
	inspect  func(context.Context, string) (desktopRun, error)
	instance string
	binding  StrictDesktopBinding
	initial  guestEvidence
	close    sync.Once

	// The session gate serializes normal exchanges. pty.mu only protects
	// the send and pending/fault state from a concurrent forced Close.
	pending bool
	fault   error
	current guestEvidence
	view    string
}

const desktopMaxTextBytes = 4096

var desktopKeys = map[string]string{
	"enter": "Return", "return": "Return", "tab": "Tab", "backspace": "BackSpace",
	"escape": "Escape", "esc": "Escape", "left": "Left", "right": "Right", "up": "Up", "down": "Down",
	"home": "Home", "end": "End", "delete": "Delete", "insert": "Insert", "pageup": "Page_Up",
	"pagedown": "Page_Down", "space": "space", "f1": "F1", "f2": "F2", "f3": "F3", "f4": "F4",
	"f5": "F5", "f6": "F6", "f7": "F7", "f8": "F8", "f9": "F9", "f10": "F10", "f11": "F11", "f12": "F12",
}

func validateDesktopText(value string) error {
	if len(value) > desktopMaxTextBytes {
		return fmt.Errorf("desktop text exceeds %d bytes", desktopMaxTextBytes)
	}
	if !utf8.ValidString(value) || strings.IndexByte(value, 0) >= 0 {
		return errors.New("desktop text must be valid UTF-8 without NUL bytes")
	}
	return nil
}

func normalizeDesktopKey(key string) (string, error) {
	if value, ok := desktopKeys[strings.ToLower(key)]; ok {
		return value, nil
	}
	if len(key) == 1 {
		c := key[0]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			return key, nil
		}
	}
	return "", errors.New("desktop key is not allowlisted")
}

func (d *Docker) StartStrictGuestDesktop(ctx context.Context, opts StrictDesktopOptions, instance string) (*StrictDesktopSession, v1.DesktopSession, error) {
	driver, err := d.startGuestDriver(ctx, opts, instance)
	if err != nil {
		return nil, v1.DesktopSession{}, err
	}
	return NewStrictDesktopSession(ctx, opts, driver)
}

func (d *Docker) startGuestDriver(ctx context.Context, opts StrictDesktopOptions, instance string) (*guestDesktop, error) {
	if err := opts.Discovery.Match(opts.Request); err != nil {
		return nil, err
	}
	if opts.Reauthorize == nil || instance == "" || opts.Info.ID == "" || opts.Info.Kind != "desktop" {
		return nil, v1.ErrCapabilityUnavailable
	}
	expires, err := time.Parse(time.RFC3339, opts.Info.ExpiresAt)
	if err != nil || !expires.After(time.Now()) {
		return nil, errors.Join(context.DeadlineExceeded, err)
	}
	startup, cancel := context.WithDeadline(ctx, expires)
	defer cancel()
	if err := opts.Reauthorize(startup); err != nil {
		return nil, err
	}
	id := opts.Info.MachineID
	live, _, _, actual, err := d.DiscoverGuestDesktops(startup, id)
	if err != nil {
		return nil, err
	}
	if instance != actual {
		return nil, errors.Join(v1.ErrCapabilityUnavailable, ErrDesktopEvidenceLost)
	}
	if err := live.Match(opts.Request); err != nil {
		return nil, err
	}
	g := &guestDesktop{instance: instance, inspect: d.inspectGuestDesktop}
	g.binding.MachineID = id
	start := func(ctx context.Context, id string, cmd Command, size TerminalSize) (*ContainerTerminal, error) {
		return d.startTerminal(ctx, id, cmd, size, func(ctx context.Context) error {
			if err := g.checkRun(ctx); err != nil {
				return err
			}
			if err := opts.Reauthorize(ctx); err != nil {
				return err
			}
			return ctx.Err()
		})
	}
	if err := g.launch(startup, opts.Request, start); err != nil {
		return nil, err
	}
	return g, nil
}

func (g *guestDesktop) launch(ctx context.Context, req v1.DesktopStrictCreate, start desktopTerminalStart) error {
	var seed [32]byte
	rand.Read(seed[:])
	nonce := hex.EncodeToString(seed[:])
	cmd := desktopWorkerCommand(desktopOptions{width: req.Width, height: req.Height}, req.Require.AppID, nonce)
	_, err := startDesktopWorker(ctx, g.binding.MachineID, cmd, start, func(s *desktopPTY, ctx context.Context) error {
		g.pty = s
		msg, err := s.readGuestReply(ctx, 0)
		if err != nil {
			return fmt.Errorf("start private desktop: %w", err)
		}
		if err := g.bindReady(msg, req, nonce); err != nil {
			return err
		}
		// One small terminal input frame per batch. Bound both the send and
		// any overlapping keepalive sharing the terminal's writer lock.
		s.term.writeMu.Lock()
		s.term.writeTimeout = 250 * time.Millisecond
		s.term.writeMu.Unlock()
		return nil
	})
	return err
}

func (g *guestDesktop) checkRun(ctx context.Context) error {
	check, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	run, err := g.inspect(check, g.binding.MachineID)
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return err
	}
	if err != nil || run.instance != g.instance {
		return errors.Join(ErrDesktopEvidenceLost, err)
	}
	return ctx.Err()
}

func (g *guestDesktop) Binding(ctx context.Context, target StrictDesktopTarget) (StrictDesktopBinding, error) {
	if err := g.checkRun(ctx); err != nil {
		return StrictDesktopBinding{}, err
	}
	req := guestRequest{Op: "check", Target: target.Action.Kind}
	if target != (StrictDesktopTarget{}) {
		if target.Ref != "" || target.WindowID != "" || !slices.Contains(g.binding.Bound.Actions, target.Action) {
			return StrictDesktopBinding{}, v1.ErrCapabilityUnavailable
		}
		if target.Action.Kind == "click" {
			req.X, req.Y = &target.X, &target.Y
		}
		if target.Action.Kind == "key" {
			key, err := normalizeDesktopKey(target.Action.Key)
			if err != nil {
				return StrictDesktopBinding{}, err
			}
			req.Key = key
		}
	}
	r, err := g.exchange(ctx, req, nil)
	if err != nil {
		return StrictDesktopBinding{}, err
	}
	b := g.binding
	b.View = r.View
	return b, nil
}

func (g *guestDesktop) Screenshot(ctx context.Context) (v1.DesktopScreenshotResult, error) {
	r, err := g.exchange(ctx, guestRequest{Op: "screenshot"}, nil)
	if err != nil {
		return v1.DesktopScreenshotResult{}, err
	}
	d := g.binding.Display
	return v1.DesktopScreenshotResult{
		PNG: r.png, DisplayID: d.ID, Width: d.Width, Height: d.Height,
		DisplayWidth: d.Width, DisplayHeight: d.Height, ScaleFactor: d.ScaleFactor,
	}, nil
}

func (*guestDesktop) Snapshot(context.Context, v1.DesktopElementQuery) (v1.DesktopSnapshot, error) {
	return v1.DesktopSnapshot{}, v1.ErrCapabilityUnavailable
}

func (g *guestDesktop) Execute(ctx context.Context, a v1.DesktopStrictAction, dispatch StrictDesktopDispatch) (StrictDesktopReceipt, error) {
	if dispatch == nil || !slices.Contains(g.binding.Bound.Actions, a.Spec()) {
		return StrictDesktopReceipt{}, v1.ErrCapabilityUnavailable
	}
	req := guestRequest{Op: a.Kind, X: a.X, Y: a.Y}
	var remaining string
	switch a.Kind {
	case "key":
		key, err := normalizeDesktopKey(a.Key)
		if err != nil {
			return StrictDesktopReceipt{}, err
		}
		req.Key = key
	case "type":
		if a.Text == nil {
			return StrictDesktopReceipt{}, errors.New("missing desktop text")
		}
		if err := validateDesktopText(*a.Text); err != nil {
			return StrictDesktopReceipt{}, err
		}
		remaining = *a.Text
	}
	verified := true
	for {
		if a.Kind == "type" {
			n := min(len(remaining), desktopGuestBatchBytes)
			for n < len(remaining) && !utf8.RuneStart(remaining[n]) {
				n--
			}
			req.Text, remaining = new(remaining[:n]), remaining[n:]
		}
		r, err := g.exchange(ctx, req, dispatch)
		if err != nil {
			return StrictDesktopReceipt{}, err
		}
		verified = verified && r.Verified
		if remaining == "" {
			return StrictDesktopReceipt{EffectReadBack: verified}, nil
		}
	}
}

func (g *guestDesktop) Stop(ctx context.Context) error {
	_, err := g.exchange(ctx, guestRequest{Op: "stop"}, nil)
	return err
}

func (g *guestDesktop) Done() <-chan struct{} { return g.pty.term.done }

// The launcher acknowledges reclamation only after the editor and private
// display have exited. Also require clean output EOF and the PTY exit status.
func (s *desktopPTY) waitGuestExit(ctx context.Context, id uint64, result error) error {
	if ctx.Err() != nil && errors.Is(result, ctx.Err()) {
		return result
	}
	_, err := s.readGuestReply(ctx, id)
	if err == nil {
		err = errors.New("unexpected private desktop reply after close")
	}
	if !errors.Is(err, io.EOF) {
		result = errors.Join(result, err)
	}
	if ctx.Err() != nil && errors.Is(result, ctx.Err()) {
		return result
	}
	return errors.Join(result, s.waitExit(ctx))
}

func (g *guestDesktop) Close() error {
	s := g.pty
	g.close.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer cancel()
		req := guestRequest{Op: "close"}
		err := g.send(&req)
		if err != nil {
			// Close also drains an interrupted PTY. Preserve a nonzero exit
			// even when the terminal was still alive at the point of failure.
			s.closeErr = errors.Join(s.finish(err), s.waitExit(ctx))
			return
		}
		_, err = g.receive(ctx, req)
		// The editor can report a fault before the display manager reports
		// a second cleanup error. Drain both before cancellation.
		s.closeErr = s.finish(s.waitGuestExit(ctx, req.ID, err))
	})
	return s.closeErr
}
