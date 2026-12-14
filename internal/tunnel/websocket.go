package tunnel

import (
	"context"
	"encoding/binary"
	"errors"
	"net/http"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"
)

const (
	wsTextToGAM     byte = 3
	wsBinaryToGAM   byte = 4
	wsTextFromGAM   byte = 5
	wsBinaryFromGAM byte = 6
)

// TunnelWSHandler serves trusted, in-process duplex streams. Implementations
// must honor ctx and call Ready only after checking the route and capability.
type TunnelWSHandler interface {
	HandleTunnelWS(ctx context.Context, path string, headers http.Header, conn TunnelWSConn) error
}

// TunnelWSConn preserves WebSocket message boundaries, with at most
// MaxWebSocketMessageBytes per message. One reader and one writer may run concurrently.
// Close unblocks reads; the tunnel sends ws_close after the handler returns.
type TunnelWSConn interface {
	Ready() error
	ReadMessage() (int, []byte, error)
	WriteMessage(kind int, data []byte) error
	Close() error
}

// WSCloseError carries an intentional, public close reason. Ordinary handler
// errors and panics are replaced with a generic message before crossing the tunnel.
type WSCloseError struct {
	Status  int
	Message string
}

func (e *WSCloseError) Error() string { return e.Message }

type wsMessage struct {
	kind int
	data []byte
}

type wsStream struct {
	connection *connection
	id         string
	ctx        context.Context
	cancel     context.CancelCauseFunc
	incoming   chan wsMessage
	writeMu    sync.Mutex
	ready      bool
}

func (s *connection) wsStream(id string) *wsStream {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.duplex[id]
}

func (s *connection) openWS(f controlFrame) error {
	s.mu.Lock()
	duplicate := s.streams[f.StreamID] != nil || s.duplex[f.StreamID] != nil
	full := len(s.streams)+len(s.duplex) >= maxStreams
	s.mu.Unlock()
	if duplicate {
		return errors.New("duplicate tunnel stream ID")
	}
	if full {
		return s.closeWS(f.StreamID, websocket.CloseTryAgainLater, "too many tunnel streams")
	}
	handler := s.cfg.WSHandler
	if handler == nil {
		if detected, ok := s.cfg.Handler.(TunnelWSHandler); ok {
			handler = detected
		}
	}
	if handler == nil {
		return s.closeWS(f.StreamID, websocket.ClosePolicyViolation, "tunnel WebSocket streams are not enabled")
	}
	// Reuse HTTP's path validation and private header injection. No HTTP
	// upgrade, browser Origin check, or external loopback request is involved.
	if f.Method != "" && f.Method != http.MethodGet {
		return s.closeWS(f.StreamID, websocket.ClosePolicyViolation, "invalid tunnel WebSocket method")
	}
	f.Method = http.MethodGet
	req, err := tunnelRequest(s.ctx, f, http.NoBody, s.cfg.LocalServerToken)
	if err != nil || req.URL.Path == "/healthz" {
		return s.closeWS(f.StreamID, websocket.ClosePolicyViolation, "invalid tunnel WebSocket path")
	}
	ctx, cancel := context.WithCancelCause(s.ctx)
	stream := &wsStream{connection: s, id: f.StreamID, ctx: ctx, cancel: cancel, incoming: make(chan wsMessage, maxQueuedWSChunks)}
	s.mu.Lock()
	s.duplex[f.StreamID] = stream
	s.mu.Unlock()
	s.wg.Go(func() { s.serveWS(stream, handler, f.Path, req.Header) })
	return nil
}

func (s *connection) serveWS(stream *wsStream, handler TunnelWSHandler, path string, headers http.Header) {
	var err error
	defer func() {
		if recover() != nil {
			err = errors.New("tunnel WebSocket handler panicked")
		}
		if cause := context.Cause(stream.ctx); cause != nil && !errors.Is(cause, context.Canceled) {
			err = cause
		}
		stream.cancel(context.Canceled)
		s.mu.Lock()
		delete(s.duplex, stream.id)
		s.mu.Unlock()
		status, message := wsCloseReason(err)
		// write cancels the physical connection on failure; there is nothing
		// left to send when the peer or parent context has already disconnected.
		s.closeWS(stream.id, status, message) //nolint:errcheck // The connection writer owns and handles transport failure.
	}()
	err = handler.HandleTunnelWS(stream.ctx, path, headers, stream)
}

func wsCloseReason(err error) (int, string) {
	if err == nil || errors.Is(err, context.Canceled) {
		return websocket.CloseNormalClosure, ""
	}
	var public *WSCloseError
	if errors.As(err, &public) {
		return public.Status, public.Message
	}
	return websocket.CloseInternalServerErr, "tunnel WebSocket handler failed"
}

func (s *connection) closeWS(id string, status int, message string) error {
	return s.send(controlFrame{Type: "ws_close", StreamID: id, Status: status, Error: message}, time.Time{})
}

func (s *wsStream) Ready() error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if s.ready {
		return nil
	}
	if err := s.connection.send(controlFrame{Type: "ws_ready", StreamID: s.id, Status: http.StatusSwitchingProtocols}, time.Time{}); err != nil {
		return err
	}
	s.ready = true
	return nil
}

func (s *wsStream) ReadMessage() (int, []byte, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, nil, context.Cause(s.ctx)
	}
	select {
	case <-s.ctx.Done():
		return 0, nil, context.Cause(s.ctx)
	case msg := <-s.incoming:
		return msg.kind, msg.data, nil
	}
}

func (s *wsStream) WriteMessage(kind int, data []byte) error {
	chunkKind := wsTextFromGAM
	switch kind {
	case websocket.TextMessage:
		if !utf8.Valid(data) {
			return errors.New("invalid tunnel WebSocket text")
		}
	case websocket.BinaryMessage:
		chunkKind = wsBinaryFromGAM
	default:
		return errors.New("unsupported tunnel WebSocket message kind")
	}
	if len(data) > MaxWebSocketMessageBytes {
		return &WSCloseError{Status: websocket.CloseMessageTooBig, Message: "tunnel WebSocket message exceeds 2 MiB"}
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if err := s.ctx.Err(); err != nil {
		return err
	}
	if !s.ready {
		return errors.New("tunnel WebSocket stream is not ready")
	}
	frame := make([]byte, 3+len(s.id)+len(data))
	frame[0] = chunkKind
	binary.BigEndian.PutUint16(frame[1:3], uint16(len(s.id)))
	copy(frame[3:], s.id)
	copy(frame[3+len(s.id):], data)
	return s.connection.write(websocket.BinaryMessage, frame, time.Time{})
}

func (s *wsStream) Close() error {
	s.cancel(context.Canceled)
	return nil
}

func (s *wsStream) feed(kind byte, data []byte) {
	if s.ctx.Err() != nil {
		return
	}
	msg := wsMessage{kind: websocket.BinaryMessage, data: data}
	if kind == wsTextToGAM {
		if !utf8.Valid(data) {
			s.cancel(&WSCloseError{Status: websocket.CloseInvalidFramePayloadData, Message: "invalid tunnel WebSocket text"})
			return
		}
		msg.kind = websocket.TextMessage
	}
	select {
	case s.incoming <- msg:
		return
	default:
	}
	timer := time.NewTimer(bodyQueueWait)
	defer timer.Stop()
	select {
	case s.incoming <- msg:
	case <-s.ctx.Done():
	case <-timer.C:
		s.cancel(&WSCloseError{Status: websocket.ClosePolicyViolation, Message: "tunnel WebSocket input buffer exceeded"})
	}
}
