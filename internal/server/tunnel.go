package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/gorilla/websocket"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/tunnel"
)

var _ tunnel.TunnelWSHandler = (*Server)(nil)

// HandleTunnelWS routes an authenticated tunnel stream without HTTP hijacking
// or browser-origin policy. Only explicitly supported duplex routes are allowed.
func (s *Server) HandleTunnelWS(ctx context.Context, path string, headers http.Header, conn tunnel.TunnelWSConn) error {
	closeConn := sync.OnceFunc(func() { closeConnResource(conn, "tunnel stream") })
	defer closeConn()
	err := s.withDuplex(ctx, func(ctx context.Context) error {
		stop := context.AfterFunc(ctx, closeConn)
		defer stop()
		if handled, err := s.handleTunnelPreviewRoute(ctx, path, headers, conn); handled {
			return err
		}
		mid, id, kind, ok := tunnelMachineRoute(path)
		if !ok {
			return &tunnel.WSCloseError{Status: websocket.ClosePolicyViolation, Message: "unsupported tunnel WebSocket path"}
		}
		if kind == "terminal" {
			return s.handleTunnelTerminal(ctx, mid, conn, closeConn)
		}
		return s.handleTunnelComputer(ctx, mid, id, kind, conn, closeConn)
	})
	if errors.Is(err, errDuplexShutdown) {
		return &tunnel.WSCloseError{Status: websocket.CloseGoingAway, Message: err.Error()}
	}
	return err
}

func (s *Server) handleTunnelTerminal(ctx context.Context, mid string, conn tunnel.TunnelWSConn, closeConn func()) error {
	m, err := s.terminalTarget(ctx, mid)
	if errors.Is(err, errNotFound) || errors.Is(err, errDisabled) {
		return &tunnel.WSCloseError{Status: websocket.ClosePolicyViolation, Message: "terminal target is unavailable or not enabled"}
	}
	if err != nil {
		return err
	}
	if err := conn.Ready(); err != nil {
		return err
	}
	readMsg := func(msg *v1.TerminalMessage) error {
		kind, data, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		if kind != websocket.TextMessage || json.Unmarshal(data, msg) != nil {
			return &tunnel.WSCloseError{Status: websocket.CloseInvalidFramePayloadData, Message: "terminal requires JSON text messages"}
		}
		return nil
	}
	writeMsg := func(msg v1.TerminalMessage) error {
		data, err := json.Marshal(msg)
		if err != nil {
			return err
		}
		return conn.WriteMessage(websocket.TextMessage, data)
	}
	return s.serveTerminalMessages(ctx, m, readMsg, writeMsg, closeConn)
}

func (s *Server) handleTunnelPreviewRoute(ctx context.Context, path string, headers http.Header, conn tunnel.TunnelWSConn) (bool, error) {
	machineID, _, target, recognized, err := parseTunnelPreview(path)
	if !recognized {
		return false, nil
	}
	if err != nil {
		return true, &tunnel.WSCloseError{Status: websocket.ClosePolicyViolation, Message: "invalid preview WebSocket path"}
	}
	if err := s.localPreviewTarget(ctx, machineID); err != nil {
		return true, &tunnel.WSCloseError{Status: websocket.ClosePolicyViolation, Message: "preview target is unavailable"}
	}
	return true, s.handleTunnelPreviewWS(ctx, target, headers, conn)
}

func (s *Server) handleTunnelComputer(ctx context.Context, mid, id, kind string, conn tunnel.TunnelWSConn, closeConn func()) error {
	serve, err := s.computerSocket(ctx, mid, id, kind)
	if err != nil {
		message := kind + " session is unavailable"
		if kind == "desktop" && errors.Is(err, errDisabled) {
			message = "desktop screencast is unavailable"
		}
		return &tunnel.WSCloseError{Status: websocket.ClosePolicyViolation, Message: message}
	}
	if err := conn.Ready(); err != nil {
		return err
	}
	serve(ctx, conn, closeConn)
	return nil
}

func (s *Server) localPreviewTarget(ctx context.Context, machineID string) error {
	m, err := s.target(ctx, machineID)
	if err != nil {
		return err
	}
	if m.Backend != "local" {
		return errDisabled
	}
	return nil
}

func (s *Server) handleTunnelPreviewWS(ctx context.Context, target url.URL, headers http.Header, conn tunnel.TunnelWSConn) error {
	upstream, err := dialPreviewWebSocket(ctx, target, headers)
	if err != nil {
		return &tunnel.WSCloseError{Status: websocket.CloseTryAgainLater, Message: "preview WebSocket upstream is unavailable"}
	}
	if err := conn.Ready(); err != nil {
		closeConnResource(upstream, "preview tunnel upstream")
		return err
	}
	relayWebSockets(ctx, conn, upstream)
	return nil
}

func tunnelMachinePath(path string) (string, string, bool) {
	u, err := url.ParseRequestURI(path)
	if err != nil || u.RawQuery != "" || u.RawPath != "" || u.IsAbs() || u.Host != "" {
		return "", "", false
	}
	rest, ok := strings.CutPrefix(u.Path, "/v1/machines/")
	if !ok {
		return "", "", false
	}
	id, route, ok := strings.Cut(rest, "/")
	return id, route, ok && (id == "local" || localRootID.MatchString(id) || resourceID.MatchString(id))
}

func tunnelMachineRoute(path string) (string, string, string, bool) {
	mid, route, ok := tunnelMachinePath(path)
	if !ok {
		return "", "", "", false
	}
	if route == "terminal" {
		return mid, "", "terminal", true
	}
	parts := strings.Split(route, "/")
	if len(parts) != 3 || parts[1] == "" || parts[2] != "screencast" {
		return "", "", "", false
	}
	switch parts[0] {
	case "browsers":
		return mid, parts[1], "browser", true
	case "desktops":
		return mid, parts[1], "desktop", true
	default:
		return "", "", "", false
	}
}
