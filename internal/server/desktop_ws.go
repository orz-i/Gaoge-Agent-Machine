package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

type desktopSocketCommand struct {
	Type       string   `json:"type"`
	Owner      string   `json:"owner,omitempty"`
	DisplayID  string   `json:"displayId,omitempty"`
	Action     string   `json:"action,omitempty"`
	CoordSpace string   `json:"coordSpace,omitempty"`
	X          float64  `json:"x,omitempty"`
	Y          float64  `json:"y,omitempty"`
	Button     string   `json:"button,omitempty"`
	DeltaX     float64  `json:"deltaX,omitempty"`
	DeltaY     float64  `json:"deltaY,omitempty"`
	ClickCount int      `json:"clickCount,omitempty"`
	Key        string   `json:"key,omitempty"`
	Text       string   `json:"text,omitempty"`
	Keys       []string `json:"keys,omitempty"`
	Modifiers  []string `json:"modifiers,omitempty"`
	MaxWidth   int      `json:"maxWidth,omitempty"`
	MaxHeight  int      `json:"maxHeight,omitempty"`
	Quality    int      `json:"quality,omitempty"`
}

type desktopSocketState struct {
	Type              string              `json:"type"`
	DisplayID         string              `json:"displayId"`
	Displays          []v1.DesktopDisplay `json:"displays"`
	ActiveWindow      string              `json:"activeWindow"`
	DesktopLocked     bool                `json:"desktopLocked"`
	ControlOwner      string              `json:"controlOwner"`
	ControlEpoch      uint64              `json:"controlEpoch"`
	ObservationNeeded bool                `json:"observationNeeded"`
	Width             int                 `json:"width"`
	Height            int                 `json:"height"`
}

type desktopSocketFrame struct {
	desktopSocketState
	Data   string `json:"data"`
	Format string `json:"format"`
}

// A single outstanding frame per connection bounds transport memory. State and
// gesture events remain independent of frame acknowledgements and pause.
type desktopSocketFlow struct {
	mu              sync.Mutex
	paused          bool
	inFlight        bool
	hasViewport     bool
	viewportQuality int
	viewportWidth   int
	viewportHeight  int
	viewportControl *machine.DesktopScreencastControl
}

func (f *desktopSocketFlow) attachViewport(control *machine.DesktopScreencastControl) {
	f.mu.Lock()
	f.viewportControl = control
	apply, quality, width, height := f.hasViewport, f.viewportQuality, f.viewportWidth, f.viewportHeight
	f.mu.Unlock()
	if apply {
		control.SetViewport(quality, width, height)
	}
}

func (f *desktopSocketFlow) setViewport(quality, maxWidth, maxHeight int) {
	f.mu.Lock()
	f.hasViewport = true
	if quality != 0 {
		f.viewportQuality = quality
	}
	if maxWidth != 0 {
		f.viewportWidth = maxWidth
	}
	if maxHeight != 0 {
		f.viewportHeight = maxHeight
	}
	control := f.viewportControl
	q, w, h := f.viewportQuality, f.viewportWidth, f.viewportHeight
	f.mu.Unlock()
	if control != nil {
		control.SetViewport(q, w, h)
	}
}

func (f *desktopSocketFlow) takeFrame() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.paused || f.inFlight {
		return false
	}
	f.inFlight = true
	return true
}

func (f *desktopSocketFlow) update(kind string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch kind {
	case "ack":
		f.inFlight = false
	case "pause":
		f.paused = true
	case "resume":
		f.paused, f.inFlight = false, false
	}
}

func desktopSocketInfo(c *computerSession, kind string) desktopSocketState {
	info := desktopSessionInfo(c)
	return desktopSocketState{Type: kind, DisplayID: info.DisplayID, Displays: info.Displays, ActiveWindow: info.ActiveWindow, DesktopLocked: info.DesktopLocked, ControlOwner: info.ControlOwner, ControlEpoch: info.ControlEpoch, ObservationNeeded: info.ObservationNeeded, Width: info.Width, Height: info.Height}
}

func (s *Server) desktopScreencast(w http.ResponseWriter, r *http.Request) {
	c, err := s.lookupDesktop(r.Context(), r.PathValue("machine"), r.PathValue("session"))
	if err != nil {
		respondError(w, err, nil)
		return
	}
	if _, ok := c.desktop.(desktopScreencaster); !ok {
		respondError(w, errDisabled, nil)
		return
	}
	if !s.beginTerminal() {
		fail(w, http.StatusServiceUnavailable, "shutdown", errors.New("service is shutting down"), nil)
		return
	}
	defer s.terminals.Done()
	conn, err := browserUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer closeTerminalResource(conn, "desktop screencast")
	conn.SetReadLimit(64 << 10)
	if err := conn.SetReadDeadline(time.Now().Add(60 * time.Second)); err != nil {
		return
	}
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(60 * time.Second)) })
	s.serveComputerSocket(r.Context(), c, conn, s.serveDesktopScreencast)
}

func (s *Server) serveDesktopScreencast(ctx context.Context, c *computerSession, read func() (int, []byte, error), write func(int, []byte) error, closeConn func() error) {
	ctx, cancel := context.WithCancel(ctx)
	closeOnce := sync.OnceFunc(func() { closeTerminalResource(browserSocketCloser{close: closeConn}, "desktop screencast") })
	stop := context.AfterFunc(ctx, closeOnce)
	defer func() { stop(); cancel(); closeOnce() }()
	writes, writerDone := make(chan browserSocketWrite), make(chan struct{})
	go s.writeBrowserFrames(ctx, cancel, write, writes, writerDone)
	defer func() { cancel(); <-writerDone }()
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	flow := &desktopSocketFlow{}
	if events, ok := c.desktop.(desktopEventSubscriber); ok {
		gestures, states := events.SubscribeEvents(ctx)
		workers.Go(func() { s.forwardDesktopEvents(ctx, cancel, c, gestures, states, writes) })
	}
	if err := s.sendBrowserValue(ctx, writes, desktopSocketInfo(c, "state")); err != nil {
		return
	}
	workers.Go(func() { s.streamDesktopSocket(ctx, cancel, c, flow, writes) })
	manual := false
	defer func() {
		if input, ok := c.desktop.(desktopManualInput); ok && manual {
			if err := input.ReleaseTrackedInputs(); err != nil {
				logDesktopRelease(err)
			}
		}
	}()
	s.readDesktopCommands(ctx, c, read, writes, flow, &manual)
}

func (s *Server) forwardDesktopEvents(ctx context.Context, cancel context.CancelFunc, c *computerSession, gestures <-chan v1.DesktopGesture, states <-chan struct{}, writes chan<- browserSocketWrite) {
	for {
		var value any
		select {
		case <-ctx.Done():
			return
		case gesture, open := <-gestures:
			if !open {
				return
			}
			value = struct {
				Type    string            `json:"type"`
				Gesture v1.DesktopGesture `json:"gesture"`
			}{"gesture", gesture}
		case _, open := <-states:
			if !open {
				return
			}
			value = desktopSocketInfo(c, "state")
		}
		if err := s.sendBrowserValue(ctx, writes, value); err != nil {
			cancel()
			return
		}
	}
}

func (s *Server) readDesktopCommands(ctx context.Context, c *computerSession, read func() (int, []byte, error), writes chan<- browserSocketWrite, flow *desktopSocketFlow, manual *bool) {
	for {
		kind, data, err := read()
		if err != nil {
			return
		}
		var command desktopSocketCommand
		if kind != websocket.TextMessage || len(data) > 64<<10 || json.Unmarshal(data, &command) != nil {
			_ = s.sendDesktopError(ctx, writes, "invalid_json", "desktop control requires bounded JSON text messages") //nolint:errcheck // The transport is about to close even if writing the error fails.
			return
		}
		if desktopManualCommand(command.Type) && desktopManualOwner(c) {
			*manual = true
		}
		if err := s.dispatchDesktopCommand(ctx, c, command, writes, flow); err != nil {
			_, code := desktopError(err)
			if code == "" {
				code = "input_rejected"
			}
			if s.sendDesktopError(ctx, writes, code, "desktop control request was rejected") != nil {
				return
			}
		}
	}
}

func (s *Server) sendDesktopError(ctx context.Context, writes chan<- browserSocketWrite, code, message string) error {
	frame := browserSocketError{Type: "error"}
	frame.Error.Code, frame.Error.Message = code, message
	switch code {
	case "input_rejected", "desktop_locked", "uipi_blocked", "hotkey_blocked":
		frame.Error.Fatal = false
	default:
		frame.Error.Fatal = true
	}
	return s.sendBrowserValue(ctx, writes, frame)
}

func tunnelDesktopRoute(path string) (string, string, bool) {
	return tunnelComputerRoute(path, "desktops")
}
