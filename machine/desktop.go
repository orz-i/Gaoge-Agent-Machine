package machine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/moby/moby/api/types/container"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
)

const (
	desktopCapabilityLabel = "org.gaoge.gam.desktop"
	desktopDefaultWidth    = 1280
	desktopDefaultHeight   = 800
	desktopMinWidth        = 320
	desktopMinHeight       = 200
	desktopMaxWidth        = 1920
	desktopMaxHeight       = 1080
	desktopMaxTextBytes    = 4096
	desktopMaxPNGBytes     = 8 << 20
	desktopMessageLimit    = 64 << 10
	// A 4 KiB input can expand to six bytes per character when JSON-escaped.
	desktopRequestLimit = 32 << 10
)

// DesktopOptions bounds the private Xvfb screen. Zero values select 1280x800.
type DesktopOptions struct {
	Width, Height int
}

// Desktop is a private, connection-scoped X11 desktop supervised by the GAM
// guest PTY. Close the session when the caller is finished with it.
type Desktop struct {
	term            *ContainerTerminal
	width           int
	height          int
	lifetime        context.Context
	cancelTransport context.CancelFunc

	// The legacy command stream is serialized by this one gate, also used
	// by the lease when the desktop is published. The negotiated driver
	// owns its gate separately and uses mu only for short PTY transitions.
	legacy   *legacyGuestGate
	mu       sync.Mutex
	nextID   uint64
	closed   bool
	closeErr error
	lines    chan desktopLine
	stopRead chan struct{}
	stopOnce sync.Once
}

type desktopLine struct {
	text string
	err  error
}

type desktopMessage struct {
	Type     string `json:"type"`
	ID       uint64 `json:"id,omitempty"`
	OK       bool   `json:"ok,omitempty"`
	Stopped  bool   `json:"stopped,omitempty"`
	Released bool   `json:"released,omitempty"`
	Error    string `json:"error,omitempty"`
	Chunk    int    `json:"chunk,omitempty"`
	Data     string `json:"data,omitempty"`
}

type desktopRequest struct {
	ID   uint64 `json:"id"`
	Op   string `json:"op"`
	X    int    `json:"x"`
	Y    int    `json:"y"`
	Text string `json:"text"`
	Key  string `json:"key,omitempty"`
}

func normalizeDesktopOptions(opts DesktopOptions) (DesktopOptions, error) {
	if opts.Width == 0 && opts.Height == 0 {
		opts.Width, opts.Height = desktopDefaultWidth, desktopDefaultHeight
	}
	if opts.Width < desktopMinWidth || opts.Width > desktopMaxWidth || opts.Height < desktopMinHeight || opts.Height > desktopMaxHeight {
		return DesktopOptions{}, fmt.Errorf("desktop size must be between %dx%d and %dx%d", desktopMinWidth, desktopMinHeight, desktopMaxWidth, desktopMaxHeight)
	}
	return opts, nil
}

func (d *Docker) desktopImageSupported(ctx context.Context, c container.InspectResponse) (bool, error) {
	if c.Config == nil || c.Image == "" {
		return false, errors.New("missing Docker image configuration")
	}
	image, err := d.client.ImageInspect(ctx, c.Image)
	if err != nil {
		return false, fmt.Errorf("inspect desktop guest image: %w", dockerError(err))
	}
	if image.Config == nil {
		return false, errors.New("missing Docker image configuration")
	}
	labels := image.Config.Labels
	return labels[desktopCapabilityLabel] == "1" && labels[guestCapabilityLabel] == "1", nil
}

// StartDesktop starts a private Xvfb display and a small graphical editor inside
// a labeled GAM desktop guest. The only control transport is the supervised
// GAM guest PTY; no display port or host path is exposed.
func (d *Docker) StartDesktop(ctx context.Context, id string, opts DesktopOptions) (*Desktop, error) {
	return startContainerDesktopWith(ctx, id, opts, func(ctx context.Context, id string) error {
		c, err := d.inspectOwned(ctx, id)
		if err != nil {
			return err
		}
		if c.State == nil || c.State.Status != "running" {
			return errors.New("machine must be running")
		}
		supported, err := d.desktopImageSupported(ctx, c)
		if err != nil {
			return err
		}
		if !supported {
			return errors.New("desktop requires a GAM desktop guest image")
		}
		return nil
	}, d.StartTerminal)
}

type desktopTerminalStart func(context.Context, string, Command, TerminalSize) (*ContainerTerminal, error)

func startContainerDesktopWith(
	ctx context.Context,
	id string,
	opts DesktopOptions,
	verifyDesktop func(ctx context.Context, id string) error,
	startTerminal desktopTerminalStart,
) (*Desktop, error) {
	opts, err := normalizeDesktopOptions(opts)
	if err != nil {
		return nil, err
	}
	if err := verifyDesktop(ctx, id); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	s, err := startDesktopWorker(ctx, id, opts, desktopWorkerCommand(opts, "", ""), startTerminal, (*Desktop).waitReady)
	if err == nil {
		go s.closeOnCancel()
	}
	return s, err
}

func desktopWorkerCommand(opts DesktopOptions, app, nonce string) Command {
	w, h := strconv.Itoa(opts.Width), strconv.Itoa(opts.Height)
	if app != "" {
		return Command{Args: []string{
			"/usr/bin/env", "-i", "PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8",
			"/usr/local/bin/node", "-e", desktopGuestWorker, w, h, app, nonce,
		}}
	}
	serverArgs := fmt.Sprintf("-screen 0 %dx%dx24 -nolisten tcp", opts.Width, opts.Height)
	return Command{Args: []string{
		"/usr/bin/xvfb-run", "--auto-servernum", "--server-args", serverArgs,
		"node", "-e", desktopLegacyWorker, w, h,
	}}
}

func startDesktopWorker(ctx context.Context, id string, opts DesktopOptions, cmd Command, startTerminal desktopTerminalStart, ready func(*Desktop, context.Context) error) (*Desktop, error) {
	// Startup is cancellable, but once ready the desktop owns its transport.
	// Parent expiry requests a graceful close before cancelling the PTY;
	// otherwise Xvfb's private scratch and Xauthority cleanup is bypassed.
	startupCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	transportCtx, cancelTransport := context.WithCancel(context.WithoutCancel(ctx))
	stopStartup := context.AfterFunc(startupCtx, cancelTransport)
	defer stopStartup()
	term, err := startTerminal(transportCtx, id, cmd, TerminalSize{Rows: 24, Cols: 80})
	if err != nil {
		cancelTransport()
		return nil, fmt.Errorf("start desktop guest worker: %w", err)
	}
	s := &Desktop{
		term: term, width: opts.Width, height: opts.Height,
		lifetime: ctx, cancelTransport: cancelTransport,
		lines: make(chan desktopLine, 16), stopRead: make(chan struct{}),
	}
	go s.readOutput()
	if err := ready(s, startupCtx); err != nil {
		return nil, s.rollback(err)
	}
	if !stopStartup() || startupCtx.Err() != nil {
		err := startupCtx.Err()
		if err == nil {
			err = context.Canceled
		}
		return nil, s.rollback(err)
	}
	return s, nil
}

func (s *Desktop) rollback(cause error) error {
	// Startup owns the unpublished transport exclusively.
	if err := s.finishLocked(nil); err != nil {
		return errors.Join(cause, &DesktopCleanupError{Err: err})
	}
	return cause
}

func (s *Desktop) waitReady(ctx context.Context) error {
	for {
		msg, readErr := s.readMessage(ctx)
		if readErr != nil {
			return fmt.Errorf("start desktop worker: %w", readErr)
		}
		switch msg.Type {
		case "ready":
			s.legacy = newLegacyGuestGate()
			s.term.writeMu.Lock()
			s.term.writeTimeout = 250 * time.Millisecond
			s.term.writeMu.Unlock()
			return nil
		case "fatal":
			return fmt.Errorf("start desktop worker: %w", s.legacyFailure(msg))
		}
	}
}

func (s *Desktop) closeOnCancel() {
	select {
	case <-s.lifetime.Done():
		s.Close() //nolint:errcheck // Close caches graceful shutdown and transport errors for the owner's next Close call.
	case <-s.term.done:
	}
}

func nonempty(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func (s *Desktop) readOutput() {
	defer close(s.lines)
	scanner := bufio.NewScanner(s.term)
	scanner.Buffer(make([]byte, 4096), desktopMessageLimit)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		select {
		case s.lines <- desktopLine{text: line}:
		case <-s.stopRead:
			return
		}
	}
	err := scanner.Err()
	if err == nil {
		err = io.EOF
	}
	select {
	case s.lines <- desktopLine{err: err}:
	case <-s.stopRead:
	}
}

func (s *Desktop) readLine(ctx context.Context) (string, error) {
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case line, ok := <-s.lines:
		if !ok {
			return "", io.EOF
		}
		return line.text, line.err
	}
}

func (s *Desktop) readMessage(ctx context.Context) (desktopMessage, error) {
	for {
		line, err := s.readLine(ctx)
		if err != nil {
			return desktopMessage{}, err
		}
		var msg desktopMessage
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			// xvfb-run may print a diagnostic before the worker reports a
			// structured startup failure. It is never treated as a command.
			continue
		}
		return msg, nil
	}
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

var desktopKeys = map[string]string{
	"enter": "Return", "return": "Return", "tab": "Tab", "backspace": "BackSpace",
	"escape": "Escape", "esc": "Escape", "left": "Left", "right": "Right", "up": "Up", "down": "Down",
	"home": "Home", "end": "End", "delete": "Delete", "insert": "Insert", "pageup": "Page_Up",
	"pagedown": "Page_Down", "space": "space", "f1": "F1", "f2": "F2", "f3": "F3", "f4": "F4",
	"f5": "F5", "f6": "F6", "f7": "F7", "f8": "F8", "f9": "F9", "f10": "F10", "f11": "F11", "f12": "F12",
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

// Click sends a left click at a coordinate inside the bounded Xvfb screen.
func (s *Desktop) Click(ctx context.Context, x, y int) error {
	return s.command(ctx, desktopRequest{Op: "click", X: x, Y: y})
}

// Type sends bounded UTF-8 text to the focused X11 window.
func (s *Desktop) Type(ctx context.Context, value string) error {
	return s.command(ctx, desktopRequest{Op: "type", Text: value})
}

// Key sends one allowlisted ordinary key, never a key combination or xdotool
// expression.
func (s *Desktop) Key(ctx context.Context, key string) error {
	return s.command(ctx, desktopRequest{Op: "key", Key: key})
}

func (s *Desktop) command(ctx context.Context, request desktopRequest) error {
	op, done, err := control.Operation(ctx, s.lifetime, s.legacy.gate, control.InheritRequest)
	if err != nil {
		return err
	}
	defer done()
	if s.legacy.lease.GuestControlled() {
		return ErrDesktopControlDenied
	}
	return s.executeLegacy(op, request, func(send func() error) error { return send() })
}

func (s *Desktop) waitResult(ctx context.Context, id uint64) (desktopMessage, error) {
	msg, err := s.readResponse(ctx, id)
	if err != nil {
		return desktopMessage{}, err
	}
	if msg.Type != "result" {
		return desktopMessage{}, errors.New("unexpected desktop protocol response")
	}
	return msg, nil
}

func (s *Desktop) readResponse(ctx context.Context, id uint64) (desktopMessage, error) {
	// Only startup may contain xvfb-run diagnostics. Never skip a damaged
	// command receipt or accept duplicate fields as proof of release.
	line, err := s.readLine(ctx)
	if err != nil {
		return desktopMessage{}, err
	}
	var msg desktopMessage
	if err := v1.DecodeDesktopJSON([]byte(line), &msg); err != nil {
		return desktopMessage{}, err
	}
	if msg.Type == "fatal" {
		return desktopMessage{}, s.legacyFailure(msg)
	}
	if msg.ID != id {
		return desktopMessage{}, errors.New("desktop protocol request ID mismatch")
	}
	return msg, nil
}

// A fatal receipt is the worker's last message. Give xvfb-run a bounded
// chance to clean up its display and Xauthority before forcing PTY shutdown.
func (s *Desktop) legacyFailure(msg desktopMessage) error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return errors.Join(errors.New(nonempty(msg.Error, "desktop worker failed")), s.waitExit(ctx))
}

// A dispatched request is never replayed after a transport or protocol failure.
// Closing the PTY does not prove whether the guest applied the requested input.
func (s *Desktop) failRequestLocked(err error) error {
	return s.finishLocked(errors.Join(ErrOutcomeUnknown, err))
}

// Screenshot captures the complete private display and returns PNG bytes.
func (s *Desktop) Screenshot(ctx context.Context) ([]byte, error) {
	op, done, err := control.Operation(ctx, s.lifetime, s.legacy.gate, control.InheritRequest)
	if err != nil {
		return nil, err
	}
	defer done()
	ctx, cancel := context.WithTimeout(op, 15*time.Second)
	defer cancel()
	id, err := s.writeRequestLocked(ctx, desktopRequest{Op: "screenshot"})
	if err != nil {
		if errors.Is(err, ErrOutcomeUnknown) {
			return nil, s.failRequestLocked(err)
		}
		return nil, err
	}
	return s.readScreenshotLocked(ctx, id)
}

func (s *Desktop) readScreenshotLocked(ctx context.Context, id uint64) ([]byte, error) {
	var image []byte
	chunk := 0
	for {
		msg, readErr := s.readResponse(ctx, id)
		if readErr != nil {
			return nil, s.failRequestLocked(readErr)
		}
		switch msg.Type {
		case "result":
			if !msg.OK {
				return nil, errors.New(nonempty(msg.Error, "desktop screenshot failed"))
			}
		case "chunk":
			var err error
			image, err = appendDesktopChunk(image, chunk, msg)
			if err != nil {
				return nil, s.failRequestLocked(err)
			}
			chunk++
		case "done":
			if !bytes.HasPrefix(image, []byte("\x89PNG\r\n\x1a\n")) {
				return nil, errors.New("desktop screenshot is not a PNG")
			}
			return image, nil
		default:
			return nil, s.failRequestLocked(errors.New("unexpected desktop screenshot response"))
		}
	}
}

func appendDesktopChunk(image []byte, chunk int, msg desktopMessage) ([]byte, error) {
	if msg.Chunk != chunk {
		return nil, errors.New("desktop screenshot chunks are out of order")
	}
	data, err := base64.StdEncoding.DecodeString(msg.Data)
	if err != nil || len(image)+len(data) > desktopMaxPNGBytes {
		return nil, errors.New("invalid or oversized desktop screenshot")
	}
	return append(image, data...), nil
}

func (s *Desktop) writeRequestLocked(ctx context.Context, req desktopRequest) (uint64, error) {
	if s.closed {
		return 0, ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if s.nextID >= 1<<53-1 {
		return 0, errors.New("desktop request ID exhausted")
	}
	s.nextID++
	req.ID = s.nextID
	request, err := json.Marshal(req)
	if err != nil {
		return 0, err
	}
	if _, err = s.term.Write(append(request, '\n')); err != nil {
		return 0, fmt.Errorf("%w: send desktop control: %w", ErrOutcomeUnknown, err)
	}
	return req.ID, nil
}

func (s *Desktop) finishLocked(err error) error {
	if s.closed {
		return s.closeErr
	}
	s.closed = true
	s.closeErr = s.finish(err)
	return s.closeErr
}

func (s *Desktop) finish(err error) error {
	s.stopOnce.Do(func() { close(s.stopRead) })
	defer s.cancelTransport()
	return errors.Join(err, s.term.Close())
}

func (s *Desktop) waitExit(ctx context.Context) error {
	result, err := s.term.Wait(ctx)
	if err != nil {
		return err
	}
	if result.ExitCode != 0 || result.Cancelled || result.Signal != "" {
		return fmt.Errorf("desktop worker exited with status %d (cancelled=%t signal=%s)", result.ExitCode, result.Cancelled, result.Signal)
	}
	return nil
}

// Close asks the guest worker to exit normally so xvfb-run can remove its
// private Xauthority file and stop the owned Xvfb server. It falls back to the
// supervised PTY cancellation if the worker does not finish promptly.
func (s *Desktop) Close() error {
	<-s.legacy.gate
	defer func() { s.legacy.gate <- struct{}{} }()
	if s.closed {
		return s.closeErr
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	id, err := s.writeRequestLocked(ctx, desktopRequest{Op: "close"})
	if err == nil {
		var msg desktopMessage
		msg, err = s.waitResult(ctx, id)
		if err == nil && msg != (desktopMessage{Type: "result", ID: id, OK: true}) {
			err = errors.New(nonempty(msg.Error, "desktop worker close failed"))
		}
	}
	if err == nil {
		err = s.waitExit(ctx)
	}
	// A process exit alone does not prove the graphical cleanup ran.
	// Preserve a failed graceful-close exchange even when the PTY stopped.
	return s.finishLocked(err)
}
