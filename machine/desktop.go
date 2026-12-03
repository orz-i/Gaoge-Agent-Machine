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
	Type  string `json:"type"`
	ID    uint64 `json:"id"`
	OK    bool   `json:"ok,omitempty"`
	Error string `json:"error,omitempty"`
	Chunk int    `json:"chunk,omitempty"`
	Data  string `json:"data,omitempty"`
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

// DesktopSupported reports whether the managed machine uses the dedicated GAM
// desktop guest image. It does not start a display.
func (d *Docker) DesktopSupported(ctx context.Context, id string) (bool, error) {
	c, err := d.inspectOwned(ctx, id)
	if err != nil {
		return false, err
	}
	return d.desktopImageSupported(ctx, c)
}

func (d *Docker) desktopImageSupported(ctx context.Context, c container.InspectResponse) (bool, error) {
	if c.Config == nil || c.Image == "" {
		return false, errors.New("missing Docker image configuration")
	}
	image, err := d.client.ImageInspect(ctx, c.Image)
	if err != nil {
		return false, fmt.Errorf("inspect desktop guest image: %w", err)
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

func startContainerDesktopWith(
	ctx context.Context,
	id string,
	opts DesktopOptions,
	verifyDesktop func(ctx context.Context, id string) error,
	startTerminal func(ctx context.Context, id string, req Command, size TerminalSize) (*ContainerTerminal, error),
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

	serverArgs := fmt.Sprintf("-screen 0 %dx%dx24 -nolisten tcp", opts.Width, opts.Height)
	cmd := Command{Args: []string{
		"/usr/bin/xvfb-run", "--auto-servernum", "--server-args", serverArgs,
		"node", "-e", desktopGuestWorker, strconv.Itoa(opts.Width), strconv.Itoa(opts.Height),
	}}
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
	if err := s.waitReady(startupCtx); err != nil {
		return nil, errors.Join(err, s.abort())
	}
	if !stopStartup() || startupCtx.Err() != nil {
		err := startupCtx.Err()
		if err == nil {
			err = context.Canceled
		}
		return nil, errors.Join(err, s.abort())
	}
	go s.closeOnCancel()
	return s, nil
}

func (s *Desktop) waitReady(ctx context.Context) error {
	for {
		msg, readErr := s.readMessage(ctx)
		if readErr != nil {
			return fmt.Errorf("start desktop worker: %w", readErr)
		}
		switch msg.Type {
		case "ready":
			return nil
		case "fatal":
			return fmt.Errorf("start desktop worker: %s", nonempty(msg.Error, "guest worker failed"))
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

func (s *Desktop) readMessage(ctx context.Context) (desktopMessage, error) {
	for {
		select {
		case <-ctx.Done():
			return desktopMessage{}, ctx.Err()
		case line, ok := <-s.lines:
			if !ok {
				return desktopMessage{}, io.EOF
			}
			if line.err != nil {
				return desktopMessage{}, line.err
			}
			var msg desktopMessage
			if err := json.Unmarshal([]byte(line.text), &msg); err != nil {
				// xvfb-run may print a diagnostic before the worker reports a
				// structured startup failure. It is never treated as a command.
				continue
			}
			return msg, nil
		}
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
	if x < 0 || y < 0 || x >= s.width || y >= s.height {
		return errors.New("desktop click is outside the screen")
	}
	return s.command(ctx, desktopRequest{Op: "click", X: x, Y: y})
}

// Type sends bounded UTF-8 text to the focused X11 window.
func (s *Desktop) Type(ctx context.Context, value string) error {
	if err := validateDesktopText(value); err != nil {
		return err
	}
	return s.command(ctx, desktopRequest{Op: "type", Text: value})
}

// Key sends one allowlisted ordinary key, never a key combination or xdotool
// expression.
func (s *Desktop) Key(ctx context.Context, key string) error {
	key, err := normalizeDesktopKey(key)
	if err != nil {
		return err
	}
	return s.command(ctx, desktopRequest{Op: "key", Key: key})
}

func (s *Desktop) command(ctx context.Context, request desktopRequest) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.lifetime.Err() != nil {
		return ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	request.ID = s.nextID + 1
	if request.ID == 0 {
		return errors.New("desktop request ID exhausted")
	}
	s.nextID = request.ID
	encoded, err := json.Marshal(request)
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	if _, err := s.term.Write(encoded); err != nil {
		return s.failRequestLocked(fmt.Errorf("send desktop control: %w", err))
	}
	msg, err := s.waitResult(ctx, request.ID)
	if err != nil {
		return s.failRequestLocked(err)
	}
	if !msg.OK {
		return errors.New(nonempty(msg.Error, "desktop command failed"))
	}
	return nil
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
	msg, err := s.readMessage(ctx)
	if err != nil {
		return desktopMessage{}, err
	}
	if msg.Type == "fatal" {
		return desktopMessage{}, errors.New(nonempty(msg.Error, "desktop worker failed"))
	}
	if msg.ID != id {
		return desktopMessage{}, errors.New("desktop protocol request ID mismatch")
	}
	return msg, nil
}

// A dispatched request is never replayed after a transport or protocol failure.
// Closing the PTY does not prove whether the guest applied the requested input.
func (s *Desktop) failRequestLocked(err error) error {
	return errors.Join(ErrOutcomeUnknown, err, s.abortLocked())
}

// Screenshot captures the complete private display and returns PNG bytes.
func (s *Desktop) Screenshot(ctx context.Context) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.lifetime.Err() != nil {
		return nil, ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	id, err := s.writeRequestLocked(ctx, "screenshot")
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

func (s *Desktop) writeRequestLocked(ctx context.Context, op string) (uint64, error) {
	if s.closed {
		return 0, ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	id := s.nextID + 1
	if id == 0 {
		return 0, errors.New("desktop request ID exhausted")
	}
	s.nextID = id
	request, err := json.Marshal(desktopRequest{ID: id, Op: op})
	if err != nil {
		return 0, err
	}
	if _, err = s.term.Write(append(request, '\n')); err != nil {
		return 0, fmt.Errorf("%w: send desktop control: %w", ErrOutcomeUnknown, err)
	}
	return id, nil
}

func (s *Desktop) abort() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.abortLocked()
}

func (s *Desktop) abortLocked() error {
	if s.closed {
		return s.closeErr
	}
	s.closed = true
	s.stopOnce.Do(func() { close(s.stopRead) })
	defer s.cancelTransport()
	s.closeErr = s.term.Close()
	return s.closeErr
}

// Close asks the guest worker to exit normally so xvfb-run can remove its
// private Xauthority file and stop the owned Xvfb server. It falls back to the
// supervised PTY cancellation if the worker does not finish promptly.
func (s *Desktop) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return s.closeErr
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	id, err := s.writeRequestLocked(ctx, "close")
	if err == nil {
		var msg desktopMessage
		msg, err = s.waitResult(ctx, id)
		if err == nil && !msg.OK {
			err = errors.New(nonempty(msg.Error, "desktop worker close failed"))
		}
	}
	if err == nil {
		result, waitErr := s.term.Wait(ctx)
		if waitErr != nil {
			err = waitErr
		} else if result.ExitCode != 0 {
			err = fmt.Errorf("desktop worker exited with status %d", result.ExitCode)
		}
	}
	s.closed = true
	s.stopOnce.Do(func() { close(s.stopRead) })
	defer s.cancelTransport()
	// A process exit alone does not prove the graphical cleanup ran.
	// Preserve a failed graceful-close exchange even when the PTY stopped.
	s.closeErr = errors.Join(err, s.term.Close())
	return s.closeErr
}

// desktopGuestWorker runs inside xvfb-run. All external tools receive fixed
// argv vectors; caller data is parsed as JSON and passed as a single argument.
const desktopGuestWorker = `
'use strict';
const { spawn } = require('node:child_process');
const fs = require('node:fs');
const path = require('node:path');
const width = Number(process.argv[1]);
const height = Number(process.argv[2]);
const maxText = 4096;
const maxRequest = 32 * 1024;
const maxPNG = 8 * 1024 * 1024;
let input = '';
let closed = false;
let serial = 0;
let fixture;
let tempDir;
function emit(value) { process.stdout.write(JSON.stringify(value) + '\n'); }
function delay(ms) { return new Promise(resolve => setTimeout(resolve, ms)); }
function run(file, args, timeout = 7000) {
  return new Promise((resolve, reject) => {
    let stdout = '';
    let stderr = '';
    let settled = false;
    const child = spawn(file, args, { stdio: ['ignore', 'pipe', 'pipe'] });
    const timer = setTimeout(() => { child.kill('SIGKILL'); finish(new Error(file + ' timed out')); }, timeout);
    function finish(error, result) {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      if (error) reject(error); else resolve(result);
    }
    child.stdout.on('data', chunk => { if (stdout.length < 65536) stdout += chunk.toString(); });
    child.stderr.on('data', chunk => { if (stderr.length < 8192) stderr += chunk.toString(); });
    child.on('error', error => finish(error));
    child.on('close', (code, signal) => {
      if (code !== 0) finish(new Error(file + ' failed (' + (signal || code) + '): ' + stderr.trim()));
      else finish(null, stdout.trim());
    });
  });
}
function validateKey(key) {
  if (typeof key !== 'string' || key.length === 0 || key.length > 16) return false;
  return /^[A-Za-z0-9]$/.test(key) || /^(Return|Tab|BackSpace|Escape|Left|Right|Up|Down|Home|End|Delete|Insert|Page_Up|Page_Down|space|F([1-9]|1[0-2]))$/.test(key);
}
async function start() {
  if (!process.stdin.isTTY || typeof process.stdin.setRawMode !== 'function') throw new Error('desktop worker requires its supervised PTY');
  process.stdin.setRawMode(true);
  process.stdin.setEncoding('utf8');
  tempDir = fs.mkdtempSync('/tmp/gam-desktop-');
  const script = path.join(tempDir, 'editor.tcl');
  const notePath = path.join(tempDir, 'note.txt');
  fs.writeFileSync(script, [
    'wm title . {GAM Desktop}',
    'wm geometry . ' + width + 'x' + height + '+0+0',
    'wm resizable . 0 0',
    'text .note -wrap word -font {TkFixedFont 12}',
    'place .note -x 8 -y 48 -width ' + (width - 16) + ' -height ' + (height - 56),
    'button .save -text {Save draft} -command {set fd [open [lindex $argv 0] w]; puts -nonewline $fd [.note get 1.0 end-1c]; close $fd}',
    'place .save -x 8 -y 8 -width 120 -height 32',
    'focus -force .note'
  ].join('\n'));
  fixture = spawn('/usr/bin/wish', [script, notePath], { stdio: ['ignore', 'ignore', 'pipe'] });
  let fixtureError = '';
  fixture.stderr.on('data', chunk => { if (fixtureError.length < 8192) fixtureError += chunk.toString(); });
  fixture.on('error', error => emit({ type: 'fatal', error: error.message }));
  for (let attempt = 0; attempt < 100; attempt++) {
    if (fixture.exitCode !== null) throw new Error('desktop editor exited during startup: ' + fixtureError.trim());
    const found = await run('xdotool', ['search', '--onlyvisible', '--name', '^GAM Desktop$'], 1000).catch(() => '');
    const window = found.split(/\s+/).find(value => /^[0-9]+$/.test(value));
    if (window) {
      await run('xdotool', ['windowfocus', window]);
      emit({ type: 'ready' });
      return;
    }
    await delay(50);
  }
  throw new Error('desktop editor did not become visible');
}
async function perform(request) {
  if (!request || !Number.isSafeInteger(request.id) || request.id < 1 || typeof request.op !== 'string') throw new Error('invalid desktop request');
  switch (request.op) {
    case 'click': {
      if (!Number.isInteger(request.x) || !Number.isInteger(request.y) || request.x < 0 || request.y < 0 || request.x >= width || request.y >= height) throw new Error('click is outside the desktop screen');
      await run('xdotool', ['mousemove', String(request.x), String(request.y), 'click', '1']);
      emit({ type: 'result', id: request.id, ok: true });
      return;
    }
    case 'type': {
      if (typeof request.text !== 'string' || Buffer.byteLength(request.text, 'utf8') > maxText || request.text.includes('\0')) throw new Error('text exceeds desktop input bounds');
      if (request.text.length > 0) await run('xdotool', ['type', '--clearmodifiers', '--delay', '1', '--', request.text], 10000);
      emit({ type: 'result', id: request.id, ok: true });
      return;
    }
    case 'key': {
      if (!validateKey(request.key)) throw new Error('key is not allowlisted');
      await run('xdotool', ['key', request.key]);
      emit({ type: 'result', id: request.id, ok: true });
      return;
    }
    case 'screenshot': {
      const file = path.join(tempDir, 'screen-' + (++serial) + '.png');
      await run('scrot', ['--overwrite', file]);
      const png = fs.readFileSync(file);
      fs.unlinkSync(file);
      if (png.length < 8 || png.length > maxPNG || !png.subarray(0, 8).equals(Buffer.from([137, 80, 78, 71, 13, 10, 26, 10]))) throw new Error('screenshot tool returned an invalid or oversized PNG');
      const part = 24 * 1024;
      for (let offset = 0, index = 0; offset < png.length; offset += part, index++) {
        emit({ type: 'chunk', id: request.id, chunk: index, data: png.subarray(offset, Math.min(offset + part, png.length)).toString('base64') });
      }
      emit({ type: 'done', id: request.id });
      return;
    }
    case 'close': {
      emit({ type: 'result', id: request.id, ok: true });
      closed = true;
      if (fixture && fixture.exitCode === null) fixture.kill('SIGTERM');
      setTimeout(() => {
        try { if (tempDir) { for (const f of ['editor.tcl', 'note.txt']) fs.rmSync(path.join(tempDir, f), { force: true }); fs.rmdirSync(tempDir); } } catch (_) {}
        process.exit(0);
      }, 100);
      return;
    }
    default:
      throw new Error('unknown desktop operation');
  }
}
process.stdin.on('data', data => {
  input += data;
  for (;;) {
    const newline = input.indexOf('\n');
    if (newline < 0) break;
    const line = input.slice(0, newline);
    input = input.slice(newline + 1);
    if (Buffer.byteLength(line, 'utf8') > maxRequest) {
      emit({ type: 'fatal', error: 'desktop control frame too large' });
      process.exit(1); return;
    }
    if (!line || closed) continue;
    let request;
    try { request = JSON.parse(line); }
    catch (_) { emit({ type: 'fatal', error: 'invalid desktop control frame' }); process.exit(1); return; }
    perform(request).catch(error => emit({ type: 'result', id: request && request.id || 0, ok: false, error: error.message }));
  }
  if (Buffer.byteLength(input, 'utf8') > maxRequest) {
    emit({ type: 'fatal', error: 'desktop control frame too large' });
    process.exit(1);
  }
});
start().catch(error => { emit({ type: 'fatal', error: error.message }); process.exit(1); });
`
