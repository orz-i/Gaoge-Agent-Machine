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
func (s *Server) HandleTunnelWS(ctx context.Context, path string, _ http.Header, conn tunnel.TunnelWSConn) error {
	closeConn := sync.OnceFunc(func() { closeTerminalResource(conn, "tunnel stream") })
	defer closeConn()
	stop := context.AfterFunc(s.ctx, closeConn)
	defer stop()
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
