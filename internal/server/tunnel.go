package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/tunnel"
)

var _ tunnel.TunnelWSHandler = (*Server)(nil)

// HandleTunnelWS routes an authenticated tunnel stream without HTTP hijacking
// or browser-origin policy. Only explicitly supported duplex routes are allowed.
func (s *Server) HandleTunnelWS(ctx context.Context, path string, headers http.Header, conn tunnel.TunnelWSConn) error {
	if !s.beginTerminal() {
		closeTerminalResource(conn, "tunnel stream")
		return &tunnel.WSCloseError{Status: websocket.CloseGoingAway, Message: "service is shutting down"}
	}
	defer s.terminals.Done()
	closeConn := sync.OnceFunc(func() { closeTerminalResource(conn, "tunnel stream") })
	defer closeConn()
	stop := context.AfterFunc(s.ctx, closeConn)
	defer stop()
	if handled, err := s.handleTunnelPreviewRoute(ctx, path, headers, conn); handled {
		return err
	}
	if handled, err := s.handleTunnelBrowserRoute(ctx, path, conn); handled {
		return err
	}
	if handled, err := s.handleTunnelDesktopRoute(ctx, path, conn); handled {
		return err
	}
	routeID := tunnelTerminalRoute(path)
	if routeID == "" {
		return &tunnel.WSCloseError{Status: websocket.ClosePolicyViolation, Message: "unsupported tunnel WebSocket path"}
	}
	ready := false
	readMsg := func(msg *v1.TerminalMessage) error {
		// ServeTerminalDuplex calls its first read only after admission, target
		// policy and terminal capability have all been checked.
		if !ready {
			if err := conn.Ready(); err != nil {
				return err
			}
			ready = true
		}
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
	err := s.ServeTerminalDuplex(ctx, routeID, readMsg, writeMsg)
	switch {
	case errors.Is(err, errNotFound), errors.Is(err, errDisabled):
		return &tunnel.WSCloseError{Status: websocket.ClosePolicyViolation, Message: "terminal target is unavailable or not enabled"}
	case errors.Is(err, errTerminalShutdown):
		return &tunnel.WSCloseError{Status: websocket.CloseGoingAway, Message: "service is shutting down"}
	default:
		return err
	}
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

func (s *Server) handleTunnelBrowserRoute(ctx context.Context, path string, conn tunnel.TunnelWSConn) (bool, error) {
	machineID, sessionID, ok := tunnelBrowserRoute(path)
	if !ok {
		return false, nil
	}
	c, err := s.lookupBrowser(ctx, machineID, sessionID)
	if err != nil {
		return true, &tunnel.WSCloseError{Status: websocket.ClosePolicyViolation, Message: "browser session is unavailable"}
	}
	if err := conn.Ready(); err != nil {
		return true, err
	}
	browserCtx, cancel := context.WithCancel(ctx)
	stopBrowser := context.AfterFunc(c.ctx, cancel)
	defer func() { stopBrowser(); cancel() }()
	s.serveBrowserScreencast(browserCtx, c, conn.ReadMessage, conn.WriteMessage, conn.Close)
	return true, nil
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

func (s *Server) handleTunnelDesktopRoute(ctx context.Context, path string, conn tunnel.TunnelWSConn) (bool, error) {
	mid, id, ok := tunnelDesktopRoute(path)
	if !ok {
		return false, nil
	}
	c, err := s.lookupDesktop(ctx, mid, id)
	if err != nil {
		return true, &tunnel.WSCloseError{Status: websocket.ClosePolicyViolation, Message: "desktop session is unavailable"}
	}
	if _, ok := c.desktop.(desktopScreencaster); !ok {
		return true, &tunnel.WSCloseError{Status: websocket.ClosePolicyViolation, Message: "desktop screencast is unavailable"}
	}
	if err := conn.Ready(); err != nil {
		return true, err
	}
	desktopCtx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.ctx, cancel)
	defer func() { stop(); cancel() }()
	s.serveDesktopScreencast(desktopCtx, c, conn.ReadMessage, conn.WriteMessage, conn.Close)
	return true, nil
}

func (s *Server) handleTunnelPreviewWS(ctx context.Context, target url.URL, headers http.Header, conn tunnel.TunnelWSConn) error {
	dialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second, NetDialContext: strictLoopbackDial}
	upstream, response, err := dialer.DialContext(ctx, target.String(), previewWebSocketHeaders(headers))
	if response != nil && response.Body != nil {
		if closeErr := response.Body.Close(); closeErr != nil {
			err = errors.Join(err, closeErr)
		}
	}
	if err != nil {
		if upstream != nil {
			closeTerminalResource(upstream, "failed preview tunnel upstream")
		}
		return &tunnel.WSCloseError{Status: websocket.CloseTryAgainLater, Message: "preview WebSocket upstream is unavailable"}
	}
	defer closeTerminalResource(upstream, "preview tunnel upstream")
	if err := conn.Ready(); err != nil {
		return err
	}
	relayWebSockets(ctx, conn, upstream)
	return nil
}

func tunnelTerminalRoute(path string) string {
	u, err := url.ParseRequestURI(path)
	if err != nil || u.RawQuery != "" || u.RawPath != "" || u.IsAbs() || u.Host != "" {
		return ""
	}
	id, ok := strings.CutPrefix(u.Path, "/v1/machines/")
	if !ok {
		return ""
	}
	id, ok = strings.CutSuffix(id, "/terminal")
	if !ok || (id != "local" && !resourceID.MatchString(id)) {
		return ""
	}
	return id
}
