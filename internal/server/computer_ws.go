package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"

	"github.com/gorilla/websocket"
)

const computerMessageLimit = 64 << 10

type computerWS struct {
	ctx     context.Context
	cancel  context.CancelFunc
	conn    websocketRelayConn
	writeMu sync.Mutex
	kind    string
	state   func() any
	allowed func() bool
}

type computerSocketHandler func(context.Context, websocketRelayConn, func())

// Resolve capabilities before either HTTP upgrade or tunnel Ready. Only host
// desktops have a live stream. A container desktop still has an HTTP lease.
func (s *Server) computerSocket(ctx context.Context, mid, id, kind string) (computerSocketHandler, error) {
	c, err := s.lookupComputer(ctx, mid, id, kind)
	if err != nil {
		return nil, err
	}
	var serve func(*computerWS)
	var allowed func() bool
	switch kind {
	case "browser":
		serve = func(ws *computerWS) { s.serveBrowserScreencast(ws, c) }
	case "desktop":
		if c.strict != nil {
			return nil, errDisabled
		}
		host, ok := c.desktop.(hostDesktopSurface)
		if !ok {
			return nil, errDisabled
		}
		if s.desktopPolicySet {
			allowed = func() bool { return s.checkLegacySession(c) }
		}
		serve = func(ws *computerWS) { serveDesktopScreencast(ws, c, host) }
	default:
		return nil, errDisabled
	}
	return func(parent context.Context, conn websocketRelayConn, closeConn func()) {
		ctx, cancel := context.WithCancel(parent)
		stopSession := context.AfterFunc(c.ctx, cancel)
		stopClose := context.AfterFunc(ctx, closeConn)
		defer func() { stopSession(); stopClose(); cancel(); closeConn() }()
		serve(&computerWS{ctx: ctx, cancel: cancel, conn: conn, kind: kind, allowed: allowed})
	}, nil
}

func (s *Server) computerScreencast(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		serve, err := s.computerSocket(r.Context(), r.PathValue("machine"), r.PathValue("session"), kind)
		if err != nil {
			respondError(w, err, nil)
			return
		}
		err = s.withDuplex(r.Context(), func(ctx context.Context) error {
			upgradeSocket(w, r, &sameOriginUpgrader, func(conn *websocket.Conn) {
				withDirectSocket(ctx, conn, kind+" screencast", computerMessageLimit, socketReadTimeout, func(ctx context.Context, closeConn func()) {
					serve(ctx, directSocket{conn}, closeConn)
				})
			})
			return nil
		})
		respondUpgradeError(w, err)
	}
}

// Subscribe before reading initial state so a concurrent transition cannot be
// missed. Only the socket writer is serialized, never input or frame capture.
func runComputerWS[C, G any](ws *computerWS, surface liveControl[G], stream func() error, dispatch func(C) error) {
	gestures, states := surface.SubscribeEvents(ws.ctx)
	if err := ws.send(ws.state()); err != nil {
		return
	}
	var workers sync.WaitGroup
	workers.Go(func() { forwardComputerEvents(ws, gestures, states) })
	workers.Go(func() {
		err := stream()
		if err != nil && ws.ctx.Err() == nil {
			ws.report(err, "screencast_failed", "screencast stopped")
		}
		if err != nil || ws.kind == "desktop" {
			ws.cancel()
		}
	})
	defer func() { ws.cancel(); workers.Wait() }()
	readComputerCommands(ws, dispatch)
}

func forwardComputerEvents[G any](ws *computerWS, gestures <-chan G, states <-chan struct{}) {
	for {
		var value any
		select {
		case <-ws.ctx.Done():
			return
		case gesture, open := <-gestures:
			if !open {
				return
			}
			value = struct {
				Type    string `json:"type"`
				Gesture G      `json:"gesture"`
			}{"gesture", gesture}
		case _, open := <-states:
			if !open {
				return
			}
			value = ws.state()
		}
		if err := ws.send(value); err != nil {
			ws.cancel()
			return
		}
	}
}

func readComputerCommands[C any](ws *computerWS, dispatch func(C) error) {
	for ws.ctx.Err() == nil {
		kind, data, err := ws.conn.ReadMessage()
		if err != nil {
			return
		}
		var cmd C
		if !ws.decode(kind, data, &cmd) || ws.checkAccess() != nil {
			return
		}
		if err := dispatch(cmd); err != nil {
			if ws.kind == "browser" && errors.Is(err, context.Canceled) {
				return
			}
			ws.report(err, "input_rejected", "control request was rejected")
		}
	}
}

func (ws *computerWS) decode(kind int, data []byte, cmd any) bool {
	bounded := ws.kind == "desktop"
	if kind == websocket.TextMessage && (!bounded || len(data) <= computerMessageLimit) && json.Unmarshal(data, cmd) == nil {
		return true
	}
	if bounded {
		ws.report(nil, "invalid_json", "control requires bounded JSON text messages")
	} else if kind != websocket.TextMessage {
		ws.report(nil, "invalid_frame", "control requires JSON text messages")
	} else {
		ws.report(nil, "invalid_json", "control message is invalid")
	}
	return false
}

func (ws *computerWS) checkAccess() error {
	if ws.allowed != nil && !ws.allowed() {
		ws.cancel()
		return errDenied
	}
	return ws.ctx.Err()
}

func (ws *computerWS) send(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	ws.writeMu.Lock()
	defer ws.writeMu.Unlock()
	if err := ws.checkAccess(); err != nil {
		return err
	}
	if err := ws.conn.WriteMessage(websocket.TextMessage, data); err != nil {
		ws.cancel()
		return err
	}
	return nil
}

type computerSocketError struct {
	Type  string `json:"type"`
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Fatal   bool   `json:"fatal"`
	} `json:"error"`
}

func (ws *computerWS) report(err error, code, message string) {
	if ws.kind == "desktop" && err != nil {
		if _, specific := desktopError(err); specific != "" {
			code = specific
		}
	}
	frame := computerSocketError{Type: "error"}
	frame.Error.Code, frame.Error.Message = code, ws.kind+" "+message
	switch code {
	case "input_rejected", "desktop_locked", "uipi_blocked", "hotkey_blocked",
		"screen_recording_permission_required", "accessibility_permission_required":
	default:
		frame.Error.Fatal = true
	}
	if err := ws.send(frame); err != nil {
		ws.cancel()
	}
}

func transferComputerControl[G any](ws *computerWS, surface liveControl[G], owner string) error {
	previous := surface.ControlOwner()
	if err := surface.SetControlOwner(owner); err != nil {
		return err
	}
	if previous == owner {
		return ws.send(ws.state()) // No transition to broadcast.
	}
	return nil
}
