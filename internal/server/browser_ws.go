package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/tunnel"
)

var browserUpgrader = websocket.Upgrader{HandshakeTimeout: 5 * time.Second}

type browserSocketCommand struct {
	Type   string  `json:"type"`
	Owner  string  `json:"owner,omitempty"`
	Action string  `json:"action,omitempty"`
	X      float64 `json:"x,omitempty"`
	Y      float64 `json:"y,omitempty"`
	Button string  `json:"button,omitempty"`
	DeltaX float64 `json:"deltaX,omitempty"`
	DeltaY float64 `json:"deltaY,omitempty"`
	Key    string  `json:"key,omitempty"`
	Text   string  `json:"text,omitempty"`
	URL    string  `json:"url,omitempty"`
}

type browserSocketState struct {
	Type         string `json:"type"`
	URL          string `json:"url"`
	Title        string `json:"title"`
	ControlOwner string `json:"controlOwner"`
}

type browserSocketFrame struct {
	Type         string `json:"type"`
	Data         string `json:"data"`
	Width        int    `json:"width"`
	Height       int    `json:"height"`
	URL          string `json:"url"`
	Title        string `json:"title"`
	ControlOwner string `json:"controlOwner"`
}

type browserSocketError struct {
	Type  string `json:"type"`
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type browserSocketWrite struct {
	data []byte
	done chan error
}

type browserSocketCloser struct{ close func() error }

func (c browserSocketCloser) Close() error { return c.close() }

func (s *Server) browserComputer(machineID, sessionID string) *computerSession {
	s.computerMu.Lock()
	defer s.computerMu.Unlock()
	c := s.computers[sessionID]
	if c == nil || c.info.MachineID != machineID || c.info.Kind != "browser" || c.ctx.Err() != nil {
		return nil
	}
	return c
}

func (s *Server) lookupBrowser(ctx context.Context, machineID, sessionID string) (*computerSession, error) {
	m, err := s.target(ctx, machineID)
	if err != nil {
		return nil, err
	}
	if m.Backend != "local" {
		return nil, errDisabled
	}
	c := s.browserComputer(machineID, sessionID)
	if c == nil {
		return nil, errNotFound
	}
	return c, nil
}

func (s *Server) browserScreencast(w http.ResponseWriter, r *http.Request) {
	c, err := s.lookupBrowser(r.Context(), r.PathValue("machine"), r.PathValue("session"))
	if err != nil {
		respondError(w, err, nil)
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
	conn.SetReadLimit(64 << 10)
	if err := conn.SetReadDeadline(time.Now().Add(60 * time.Second)); err != nil {
		closeTerminalResource(conn, "browser screencast")
		return
	}
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(60 * time.Second)) })
	defer closeTerminalResource(conn, "browser screencast")
	ctx, cancel := context.WithCancel(r.Context())
	stop := context.AfterFunc(c.ctx, cancel)
	defer func() { stop(); cancel() }()
	pingDone := make(chan struct{})
	go s.pingBrowserSocket(ctx, cancel, conn, pingDone)
	defer func() { cancel(); <-pingDone }()
	write := func(kind int, data []byte) error {
		if err := conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
			return err
		}
		return conn.WriteMessage(kind, data)
	}
	s.serveBrowserScreencast(ctx, c, conn.ReadMessage, write, conn.Close)
}

func (s *Server) pingBrowserSocket(ctx context.Context, cancel context.CancelFunc, conn *websocket.Conn, done chan<- struct{}) {
	defer close(done)
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)); err != nil {
				cancel()
				return
			}
		}
	}
}

func (s *Server) serveBrowserScreencast(ctx context.Context, c *computerSession, read func() (int, []byte, error), write func(int, []byte) error, closeConn func() error) {
	ctx, cancel := context.WithCancel(ctx)
	closeOnce := sync.OnceFunc(func() { closeTerminalResource(browserSocketCloser{close: closeConn}, "browser screencast") })
	stopClose := context.AfterFunc(ctx, closeOnce)
	defer func() { stopClose(); cancel(); closeOnce() }()
	writes := make(chan browserSocketWrite)
	writerDone := make(chan struct{})
	go s.writeBrowserFrames(ctx, cancel, write, writes, writerDone)
	defer func() { cancel(); <-writerDone }()
	if err := s.sendBrowserState(ctx, c, writes); err != nil {
		return
	}
	screencastDone := make(chan struct{})
	go func() {
		defer close(screencastDone)
		err := c.browser.StartScreencast(ctx, 60, 1280, 800, func(data []byte, width, height int) error {
			return s.sendBrowserFrame(ctx, c, writes, data, width, height)
		})
		if err != nil && ctx.Err() == nil {
			if sendErr := s.sendBrowserError(ctx, writes, "screencast_failed", "browser screencast stopped"); sendErr != nil {
				cancel()
				return
			}
			cancel()
		}
	}()
	defer func() { cancel(); <-screencastDone }()
	for {
		kind, data, err := read()
		if err != nil {
			return
		}
		if kind != websocket.TextMessage {
			if err := s.sendBrowserError(ctx, writes, "invalid_frame", "browser control requires JSON text messages"); err != nil {
				return
			}
			return
		}
		var command browserSocketCommand
		if json.Unmarshal(data, &command) != nil {
			if err := s.sendBrowserError(ctx, writes, "invalid_json", "browser control message is invalid"); err != nil {
				return
			}
			return
		}
		if err := s.dispatchBrowserCommand(ctx, c, command, writes); err != nil {
			if errors.Is(err, context.Canceled) {
				return
			}
			if sendErr := s.sendBrowserError(ctx, writes, "input_rejected", "browser control request was rejected"); sendErr != nil {
				return
			}
		}
	}
}

func (s *Server) writeBrowserFrames(ctx context.Context, cancel context.CancelFunc, write func(int, []byte) error, writes <-chan browserSocketWrite, done chan<- struct{}) {
	defer close(done)
	for {
		select {
		case <-ctx.Done():
			return
		case frame := <-writes:
			err := write(websocket.TextMessage, frame.data)
			frame.done <- err
			close(frame.done)
			if err != nil {
				cancel()
				return
			}
		}
	}
}

func (s *Server) sendBrowserValue(ctx context.Context, writes chan<- browserSocketWrite, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	frame := browserSocketWrite{data: data, done: make(chan error, 1)}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case writes <- frame:
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-frame.done:
		return err
	}
}

func (s *Server) sendBrowserState(ctx context.Context, c *computerSession, writes chan<- browserSocketWrite) error {
	pageCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	page, err := c.browser.PageInfo(pageCtx)
	if err != nil {
		return err
	}
	return s.sendBrowserValue(ctx, writes, browserSocketState{Type: "state", URL: page.URL, Title: page.Title, ControlOwner: c.browser.ControlOwner()})
}

func (s *Server) sendBrowserFrame(ctx context.Context, c *computerSession, writes chan<- browserSocketWrite, data []byte, width, height int) error {
	pageCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	page, err := c.browser.PageInfo(pageCtx)
	if err != nil {
		return err
	}
	return s.sendBrowserValue(ctx, writes, browserSocketFrame{Type: "frame", Data: base64.StdEncoding.EncodeToString(data), Width: width, Height: height, URL: page.URL, Title: page.Title, ControlOwner: c.browser.ControlOwner()})
}

func (s *Server) sendBrowserError(ctx context.Context, writes chan<- browserSocketWrite, code, message string) error {
	frame := browserSocketError{Type: "error"}
	frame.Error.Code, frame.Error.Message = code, message
	return s.sendBrowserValue(ctx, writes, frame)
}

func (s *Server) dispatchBrowserCommand(ctx context.Context, c *computerSession, command browserSocketCommand, writes chan<- browserSocketWrite) error {
	switch command.Type {
	case "control":
		return s.dispatchBrowserControl(ctx, c, command.Owner, writes)
	case "mouse":
		return s.dispatchBrowserMouse(ctx, c, command, writes)
	case "key":
		return s.dispatchBrowserKey(ctx, c, command, writes)
	case "navigate":
		return s.dispatchBrowserNavigate(ctx, c, command.URL, writes)
	default:
		return errors.New("unsupported browser control message")
	}
}

func (s *Server) dispatchBrowserControl(ctx context.Context, c *computerSession, owner string, writes chan<- browserSocketWrite) error {
	if owner != "agent" && owner != "manual" {
		return errors.New("invalid browser owner")
	}
	if err := c.browser.SetControlOwner(owner); err != nil {
		return err
	}
	return s.sendBrowserState(ctx, c, writes)
}

func (s *Server) dispatchBrowserMouse(ctx context.Context, c *computerSession, command browserSocketCommand, writes chan<- browserSocketWrite) error {
	if err := requireManualBrowserControl(c); err != nil {
		return err
	}
	if err := c.browser.ManualMouse(ctx, command.Action, command.X, command.Y, command.Button, command.DeltaX, command.DeltaY); err != nil {
		return err
	}
	return s.sendBrowserState(ctx, c, writes)
}

func (s *Server) dispatchBrowserKey(ctx context.Context, c *computerSession, command browserSocketCommand, writes chan<- browserSocketWrite) error {
	if err := requireManualBrowserControl(c); err != nil {
		return err
	}
	if err := c.browser.ManualKey(ctx, command.Action, command.Key, command.Text); err != nil {
		return err
	}
	return s.sendBrowserState(ctx, c, writes)
}

func (s *Server) dispatchBrowserNavigate(ctx context.Context, c *computerSession, rawURL string, writes chan<- browserSocketWrite) error {
	if err := requireManualBrowserControl(c); err != nil {
		return err
	}
	if rawURL != "about:blank" {
		origin, err := browserOrigin(rawURL)
		if err != nil || !s.browserOrigins[origin] {
			return errDenied
		}
	}
	if err := c.browser.ManualNavigate(ctx, rawURL); err != nil {
		return err
	}
	return s.sendBrowserState(ctx, c, writes)
}

func requireManualBrowserControl(c *computerSession) error {
	if c.browser.ControlOwner() != "manual" {
		return errors.New("manual browser control is not active")
	}
	return nil
}

func tunnelBrowserRoute(path string) (string, string, bool) {
	u, err := url.ParseRequestURI(path)
	if err != nil || u.RawQuery != "" || u.RawPath != "" || u.IsAbs() || u.Host != "" {
		return "", "", false
	}
	rest, ok := strings.CutPrefix(u.Path, "/v1/machines/")
	if !ok {
		return "", "", false
	}
	parts := strings.Split(rest, "/")
	if len(parts) != 4 || parts[1] != "browsers" || parts[2] == "" || parts[3] != "screencast" {
		return "", "", false
	}
	machineID := parts[0]
	if machineID != "local" && !resourceID.MatchString(machineID) {
		return "", "", false
	}
	return machineID, parts[2], true
}

var _ tunnel.TunnelWSHandler = (*Server)(nil)
