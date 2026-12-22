package tunnel

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gorilla/websocket"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

const (
	MaxChunkBytes            = 64 << 10
	MaxWebSocketMessageBytes = 2 << 20
	maxStreams               = 64
	maxQueuedChunks          = 128 // At most 8 MiB waiting for each request's pipe reader.
	maxQueuedWSChunks        = 4
	bodyQueueWait            = 100 * time.Millisecond
	writeTimeout             = 15 * time.Second
	pongTimeout              = 60 * time.Second
	pingInterval             = 20 * time.Second
	maxReconnectDelay        = 30 * time.Second
)

type Config struct {
	Credentials       Credentials
	Handler           http.Handler
	WSHandler         TunnelWSHandler // Defaults to Handler when it implements TunnelWSHandler.
	LocalServerToken  string
	AllowInsecureHTTP bool
	OnDisconnect      func(error)
	// OnStateChange runs synchronously on Run's goroutine. Connected is emitted
	// only after a successful WebSocket handshake; stopped follows cancellation.
	OnStateChange func(v1.TunnelState)
}

// Run reconnects until cancellation. A broken connection cancels all its
// streams; requests are never replayed on the next connection.
func Run(ctx context.Context, cfg Config) error {
	endpoint, err := cfg.Credentials.websocketURL(cfg.AllowInsecureHTTP)
	if err != nil {
		return err
	}
	if cfg.Handler == nil || len(cfg.LocalServerToken) < 32 || strings.ContainsAny(cfg.LocalServerToken, " \t\r\n") {
		return errors.New("tunnel requires a handler and private local server token")
	}
	stateChanged := func(state v1.TunnelState) {
		if cfg.OnStateChange != nil {
			cfg.OnStateChange(state)
		}
	}
	defer stateChanged(v1.TunnelStopped)
	headers := http.Header{
		"Authorization":            {"Bearer " + cfg.Credentials.TunnelToken},
		"X-GAM-Node-ID":            {cfg.Credentials.NodePublicID},
		v1.OperationRevisionHeader: {strconv.Itoa(v1.OperationWireRevision)},
	}
	dialer := *websocket.DefaultDialer
	dialer.HandshakeTimeout = 10 * time.Second
	delay := time.Second
	for ctx.Err() == nil {
		stateChanged(v1.TunnelConnecting)
		started := time.Now()
		err = connectTunnel(ctx, &dialer, endpoint, headers, cfg, stateChanged)
		if ctx.Err() != nil {
			break
		}
		stateChanged(v1.TunnelDisconnected)
		if cfg.OnDisconnect != nil {
			cfg.OnDisconnect(err)
		}
		if time.Since(started) >= pongTimeout {
			delay = time.Second
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
		case <-timer.C:
		}
		delay = min(delay*2, maxReconnectDelay)
	}
	return nil
}

func connectTunnel(ctx context.Context, dialer *websocket.Dialer, endpoint string, headers http.Header, cfg Config, stateChanged func(v1.TunnelState)) error {
	conn, resp, dialErr := dialer.DialContext(ctx, endpoint, headers)
	if dialErr != nil {
		if resp != nil {
			if closeErr := resp.Body.Close(); closeErr != nil {
				dialErr = errors.Join(dialErr, closeErr)
			}
		}
		return fmt.Errorf("connect tunnel: %w", dialErr)
	} else if ctx.Err() != nil {
		closeTunnelConnection(conn)
		return ctx.Err()
	} else {
		stateChanged(v1.TunnelConnected)
		return serveConnection(ctx, conn, cfg)
	}
}

type controlFrame struct {
	Type     string      `json:"type"`
	StreamID string      `json:"streamID"`
	Method   string      `json:"method,omitempty"`
	Path     string      `json:"path,omitempty"`
	Headers  http.Header `json:"headers,omitempty"`
	Status   int         `json:"status,omitempty"`
	Error    string      `json:"error,omitempty"`
}

type responseStart struct {
	Type     string      `json:"type"`
	StreamID string      `json:"streamID"`
	Status   int         `json:"status"`
	Headers  http.Header `json:"headers"`
}

type responseEnd struct {
	Type     string      `json:"type"`
	StreamID string      `json:"streamID"`
	Trailers http.Header `json:"trailers"`
	Error    string      `json:"error"`
}

type connection struct {
	conn    *websocket.Conn
	cfg     Config
	ctx     context.Context
	cancel  context.CancelFunc
	writeMu sync.Mutex
	prefix  [3]byte // Binary chunk prefix, reused under writeMu.
	mu      sync.Mutex
	streams map[string]*requestStream
	duplex  map[string]*wsStream
	wg      sync.WaitGroup
}

func serveConnection(ctx context.Context, conn *websocket.Conn, cfg Config) error {
	ctx, cancel := context.WithCancel(ctx)
	s := &connection{conn: conn, cfg: cfg, ctx: ctx, cancel: cancel, streams: make(map[string]*requestStream), duplex: make(map[string]*wsStream)}
	defer func() {
		cancel()
		closeTunnelConnection(conn)
		s.mu.Lock()
		for _, stream := range s.streams {
			stream.abort(context.Canceled)
		}
		for _, stream := range s.duplex {
			stream.cancel(context.Canceled)
		}
		s.mu.Unlock()
		s.wg.Wait()
	}()
	stop := context.AfterFunc(ctx, func() { closeTunnelConnection(conn) })
	defer stop()
	conn.SetReadLimit(MaxWebSocketMessageBytes + (1 << 16))
	if err := conn.SetReadDeadline(time.Now().Add(pongTimeout)); err != nil {
		return err
	}
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(pongTimeout)) })
	conn.SetPingHandler(func(data string) error { return s.writeControl(websocket.PongMessage, []byte(data)) })
	conn.SetCloseHandler(func(code int, text string) error {
		s.writeControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, "")) //nolint:errcheck // The writer cancels and closes the connection on failure; the peer's close error remains primary.
		return &websocket.CloseError{Code: code, Text: text}
	})
	s.wg.Go(func() {
		ticker := time.NewTicker(pingInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := s.writeControl(websocket.PingMessage, nil); err != nil {
					return
				}
			}
		}
	})
	for {
		kind, data, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		switch kind {
		case websocket.TextMessage:
			if err := s.handleControl(data); err != nil {
				return err
			}
		case websocket.BinaryMessage:
			if err := s.handleChunk(data); err != nil {
				return err
			}
		default:
			return errors.New("invalid tunnel WebSocket message")
		}
	}
}

// Unmarshal has already checked the frame's shape, but it merges duplicate
// members. A second path could silently replace /strict with a legacy route.
// Struct keys fold case. Header map keys are exact here so differently cased
// HTTP fields still reach Header.Add and the handler sees all their values.
func uniqueControlKeys(dec *json.Decoder, headers bool) bool {
	opening, err := dec.Token()
	if err != nil || opening == nil {
		return err == nil && headers // Optional headers may be null.
	}
	seen := make(map[string]bool)
	var skip json.RawMessage
	for dec.More() {
		token, err := dec.Token()
		name, ok := token.(string)
		if err != nil || !ok {
			return false
		}
		if !headers {
			name = strings.ToUpper(name)
		}
		if seen[name] {
			return false
		}
		seen[name] = true
		if !headers && name == "HEADERS" {
			if !uniqueControlKeys(dec, true) {
				return false
			}
		} else if dec.Decode(&skip) != nil {
			return false
		}
	}
	_, err = dec.Token()
	return err == nil
}

func (s *connection) handleControl(data []byte) error {
	var f controlFrame
	if !utf8.Valid(data) || json.Unmarshal(data, &f) != nil || !validStreamID(f.StreamID) ||
		!uniqueControlKeys(json.NewDecoder(bytes.NewReader(data)), false) {
		return errors.New("invalid tunnel control frame")
	}
	switch f.Type {
	case "req_start":
		return s.start(f)
	case "req_end":
		if stream := s.stream(f.StreamID); stream != nil {
			stream.endBody()
		}
	case "req_cancel":
		if stream := s.stream(f.StreamID); stream != nil {
			stream.abort(context.Canceled)
		}
	case "ws_open":
		return s.openWS(f)
	case "ws_close":
		if stream := s.wsStream(f.StreamID); stream != nil {
			stream.cancel(context.Canceled)
		}
	default:
		return errors.New("unknown tunnel control frame")
	}
	return nil
}

func (s *connection) handleChunk(data []byte) error {
	if len(data) == 0 {
		return errors.New("invalid tunnel chunk kind")
	}
	switch data[0] {
	case 1:
		id, chunk, err := decodeChunk(data, 1)
		if err != nil {
			return err
		}
		if stream := s.stream(id); stream != nil {
			stream.feed(chunk)
		}
	case wsTextToGAM, wsBinaryToGAM:
		id, chunk, err := decodeChunkLimit(data, data[0], MaxWebSocketMessageBytes)
		if err != nil {
			return err
		}
		if stream := s.wsStream(id); stream != nil {
			stream.feed(data[0], chunk)
		}
	default:
		return errors.New("invalid tunnel chunk kind")
	}
	return nil
}

func validStreamID(id string) bool { return len(id) > 0 && len(id) <= 65535 && utf8.ValidString(id) }

func closeTunnelConnection(conn *websocket.Conn) {
	if err := conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		log.Printf("GAM: close tunnel connection: %v", err)
	}
}

func decodeChunk(data []byte, kind byte) (string, []byte, error) {
	return decodeChunkLimit(data, kind, MaxChunkBytes)
}

func decodeChunkLimit(data []byte, kind byte, limit int) (string, []byte, error) {
	if len(data) < 3 || data[0] != kind {
		return "", nil, errors.New("invalid tunnel chunk kind")
	}
	n := int(binary.BigEndian.Uint16(data[1:3]))
	if n == 0 || len(data) < 3+n || len(data)-(3+n) > limit || !utf8.Valid(data[3:3+n]) {
		return "", nil, errors.New("invalid tunnel chunk length or stream ID")
	}
	return string(data[3 : 3+n]), data[3+n:], nil
}

func (s *connection) write(deadline time.Time, writeMessage func() error) error {
	s.writeMu.Lock()
	if deadline.IsZero() || deadline.After(time.Now().Add(writeTimeout)) {
		deadline = time.Now().Add(writeTimeout)
	}
	err := s.ctx.Err()
	if err == nil {
		err = s.conn.SetWriteDeadline(deadline)
	}
	if err == nil {
		err = writeMessage()
	}
	s.writeMu.Unlock()
	if err != nil {
		s.cancel()
		closeTunnelConnection(s.conn)
	}
	return err
}

func (s *connection) writeChunk(kind byte, id string, data []byte, deadline time.Time) error {
	return s.write(deadline, func() error {
		w, err := s.conn.NextWriter(websocket.BinaryMessage)
		if err != nil {
			return err
		}
		s.prefix[0] = kind
		binary.BigEndian.PutUint16(s.prefix[1:], uint16(len(id)))
		if _, err = w.Write(s.prefix[:]); err == nil {
			_, err = io.WriteString(w, id)
		}
		if err == nil {
			_, err = w.Write(data)
		}
		// Close flushes the message and may be the first write to the socket.
		if closeErr := w.Close(); err == nil {
			err = closeErr
		}
		return err
	})
}

func (s *connection) writeControl(kind int, data []byte) error {
	s.writeMu.Lock()
	err := s.conn.WriteControl(kind, data, time.Now().Add(writeTimeout))
	s.writeMu.Unlock()
	if err != nil {
		s.cancel()
		closeTunnelConnection(s.conn)
	}
	return err
}

func (s *connection) send(value any, deadline time.Time) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return s.write(deadline, func() error {
		return s.conn.WriteMessage(websocket.TextMessage, data)
	})
}

func (s *connection) stream(id string) *requestStream {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.streams[id]
}

type requestStream struct {
	ctx     context.Context
	cancel  context.CancelCauseFunc
	reader  *io.PipeReader
	writer  *io.PipeWriter
	chunks  chan []byte
	inputMu sync.Mutex
	ended   bool
}

func (s *requestStream) abort(err error) {
	s.cancel(err)
	// Pipe CloseWithError always returns nil and publishes err to the peer.
	s.reader.CloseWithError(err)
	s.writer.CloseWithError(err)
}

func (s *requestStream) feed(chunk []byte) {
	s.inputMu.Lock()
	defer s.inputMu.Unlock()
	if s.ended || s.ctx.Err() != nil || len(chunk) == 0 {
		return
	}
	select {
	case s.chunks <- chunk:
		return
	default:
	}
	// Let a consuming handler apply brief backpressure during a disk/scheduler
	// stall. Bound that wait so a non-consuming stream cannot stop the reader
	// from receiving cancellation, Ping/Pong, or another stream's request.
	timer := time.NewTimer(bodyQueueWait)
	defer timer.Stop()
	select {
	case s.chunks <- chunk:
	case <-s.ctx.Done():
	case <-timer.C:
		s.abort(errors.New("tunnel request body buffer exceeded"))
	}
}

func (s *requestStream) endBody() {
	s.inputMu.Lock()
	defer s.inputMu.Unlock()
	if !s.ended {
		s.ended = true
		close(s.chunks)
	}
}

func (s *requestStream) pump() {
	for {
		select {
		case <-s.ctx.Done():
			return
		case chunk, ok := <-s.chunks:
			if !ok {
				if err := s.writer.Close(); err != nil {
					s.abort(err)
				}
				return
			}
			if _, err := s.writer.Write(chunk); err != nil {
				return
			}
		}
	}
}

func (s *connection) start(f controlFrame) error {
	s.mu.Lock()
	if s.streams[f.StreamID] != nil || s.duplex[f.StreamID] != nil {
		s.mu.Unlock()
		return errors.New("duplicate tunnel stream ID")
	}
	full := len(s.streams)+len(s.duplex) >= maxStreams
	s.mu.Unlock()
	ctx, cancel := context.WithCancelCause(s.ctx)
	reader, writer := io.Pipe()
	stream := &requestStream{ctx: ctx, cancel: cancel, reader: reader, writer: writer, chunks: make(chan []byte, maxQueuedChunks)}
	req, err := tunnelRequest(ctx, f, reader, s.cfg.LocalServerToken)
	if err != nil || full {
		stream.abort(context.Canceled)
		status, message := http.StatusBadRequest, "invalid tunnel HTTP request"
		if full {
			status, message = http.StatusServiceUnavailable, "too many tunnel streams"
		}
		w := newResponseWriter(s, f.StreamID, ctx)
		w.WriteHeader(status)
		w.finish(message)
		return w.err
	}
	s.mu.Lock()
	s.streams[f.StreamID] = stream
	s.mu.Unlock()
	s.wg.Go(stream.pump)
	s.wg.Go(func() {
		w := newResponseWriter(s, f.StreamID, ctx)
		defer func() {
			message := ""
			if recovered := recover(); recovered != nil {
				// A panic may include request data or credentials. Preserve
				// the transport error without publishing the panic value.
				message = "tunnel HTTP handler panicked"
				if !w.started {
					w.WriteHeader(http.StatusInternalServerError)
				}
			} else if cause := context.Cause(ctx); cause != nil {
				message = cause.Error()
			}
			w.finish(message)
			stream.abort(context.Canceled)
			s.mu.Lock()
			delete(s.streams, f.StreamID)
			s.mu.Unlock()
		}()
		s.cfg.Handler.ServeHTTP(w, req)
	})
	return nil
}

func tunnelRequest(ctx context.Context, f controlFrame, body io.ReadCloser, token string) (*http.Request, error) {
	switch f.Method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete:
	default:
		return nil, errors.New("unsupported tunnel HTTP method")
	}
	req, err := http.NewRequestWithContext(ctx, f.Method, "http://gam.internal"+f.Path, body)
	if err != nil {
		return nil, err
	}
	if !validTunnelPath(req, f.Path) {
		return nil, errors.New("invalid tunnel request target")
	}
	for key, values := range f.Headers {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}
	// This token belongs only to the in-process handler and never crosses the
	// tunnel. Canonicalizing before Set also replaces noncanonical auth keys.
	req.Header.Set("Authorization", "Bearer "+token)
	for _, key := range []string{"Connection", "Upgrade", "Proxy-Authorization", "Proxy-Connection", "Transfer-Encoding"} {
		req.Header.Del(key)
	}
	req.ContentLength = -1
	if raw := req.Header.Get("Content-Length"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			return nil, errors.New("invalid tunnel content length")
		}
		req.ContentLength = n
	}
	req.RequestURI = f.Path
	return req, nil
}

func validTunnelPath(req *http.Request, target string) bool {
	if target == "/healthz" {
		return req.Method == http.MethodGet
	}
	// Compare the actual handler URL, including the raw query. A fragment
	// would otherwise silently turn e.g. desktops#/strict into desktops.
	// JSON replaces unpaired surrogates with U+FFFD. Require the escaped
	// form %EF%BF%BD for an intentional replacement character in a query.
	if !strings.HasPrefix(target, "/v1/") || req.URL.RequestURI() != target || strings.ContainsAny(target, " \ufffd") {
		return false
	}
	// Reject paths subject to cleaning. Preserve escaped data and trailing
	// slashes used by preview routes, and never re-encode the query.
	for segment := range strings.SplitSeq(req.URL.Path, "/") {
		if segment == "." || segment == ".." {
			return false
		}
	}
	return !strings.Contains(req.URL.EscapedPath(), "//")
}
