package tunnel

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type wsHandlerFunc func(context.Context, string, http.Header, TunnelWSConn) error

func (f wsHandlerFunc) HandleTunnelWS(ctx context.Context, path string, headers http.Header, conn TunnelWSConn) error {
	return f(ctx, path, headers, conn)
}

type autoWSHandler struct {
	http.Handler
	wsHandlerFunc
}

func wsTransportFixture(t *testing.T, cfg Config) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	if cfg.Handler == nil {
		cfg.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	}
	cfg.LocalServerToken = strings.Repeat("p", 32)
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		upgrader := websocket.Upgrader{}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		serveConnection(ctx, conn, cfg) //nolint:errcheck // Every fixture intentionally ends by canceling or breaking its physical connection.
	}))
	conn, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if resp != nil {
		if closeErr := resp.Body.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	}
	if err != nil {
		cancel()
		srv.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		if err := conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Error(err)
		}
		srv.Close()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			t.Error("tunnel connection leaked handlers or pumps")
		}
	})
	return conn
}

func writeWSControl(t *testing.T, conn *websocket.Conn, frame controlFrame) {
	t.Helper()
	if err := conn.WriteJSON(frame); err != nil {
		t.Fatal(err)
	}
}

func readTunnelFrame(t *testing.T, conn *websocket.Conn) (int, []byte) {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	kind, data, err := conn.ReadMessage()
	if err != nil {
		t.Fatal(err)
	}
	return kind, data
}

func readWSControl(t *testing.T, conn *websocket.Conn, expected string, status int) controlFrame {
	t.Helper()
	kind, data := readTunnelFrame(t, conn)
	var frame controlFrame
	if kind != websocket.TextMessage || json.Unmarshal(data, &frame) != nil || frame.Type != expected || frame.Status != status {
		t.Fatalf("expected %s/%d, got kind=%d data=%s", expected, status, kind, data)
	}
	return frame
}

func writeWSChunk(t *testing.T, conn *websocket.Conn, id string, kind byte, data []byte) {
	t.Helper()
	frame := make([]byte, 3+len(id)+len(data))
	frame[0] = kind
	binary.BigEndian.PutUint16(frame[1:3], uint16(len(id)))
	copy(frame[3:], id)
	copy(frame[3+len(id):], data)
	if err := conn.WriteMessage(websocket.BinaryMessage, frame); err != nil {
		t.Fatal(err)
	}
}

func TestTunnelWSFramingAndAutoDetection(t *testing.T) {
	id := "流-duplex"
	messages := []struct {
		in, out byte
		payload []byte
	}{
		{3, 5, []byte(`{"text":"你好"}`)},
		{4, 6, []byte{0, 0xff, 1, 2}},
		{3, 5, nil},
		{4, 6, bytes.Repeat([]byte{0xff}, MaxChunkBytes)},
		{4, 6, bytes.Repeat([]byte{0x7f}, MaxChunkBytes+1)},
	}
	handler := wsHandlerFunc(func(_ context.Context, path string, headers http.Header, conn TunnelWSConn) error {
		if path != "/v1/future/screencast" || headers.Get("Authorization") != "Bearer "+strings.Repeat("p", 32) || headers.Get("Upgrade") != "" || headers.Get("X-Trace") != "keep" {
			return errors.New("incorrect path or private headers")
		}
		if err := conn.Ready(); err != nil {
			return err
		}
		if err := conn.Ready(); err != nil { // Idempotent; exactly one ws_ready.
			return err
		}
		for range messages {
			kind, data, err := conn.ReadMessage()
			if err != nil {
				return err
			}
			if err := conn.WriteMessage(kind, data); err != nil {
				return err
			}
		}
		return nil
	})
	conn := wsTransportFixture(t, Config{Handler: autoWSHandler{Handler: http.NotFoundHandler(), wsHandlerFunc: handler}})
	writeWSControl(t, conn, controlFrame{Type: "ws_open", StreamID: id, Path: "/v1/future/screencast", Headers: http.Header{"authorization": {"Bearer untrusted"}, "Upgrade": {"websocket"}, "X-Trace": {"keep"}}})
	if frame := readWSControl(t, conn, "ws_ready", 101); frame.StreamID != id {
		t.Fatalf("ready stream ID changed: %+v", frame)
	}
	for _, msg := range messages {
		writeWSChunk(t, conn, id, msg.in, msg.payload)
		kind, data := readTunnelFrame(t, conn)
		if kind != websocket.BinaryMessage || len(data) != 3+len(id)+len(msg.payload) || data[0] != msg.out || int(binary.BigEndian.Uint16(data[1:3])) != len(id) || string(data[3:3+len(id)]) != id || !bytes.Equal(data[3+len(id):], msg.payload) {
			t.Fatalf("kind %d round trip changed wire layout or message boundary", msg.in)
		}
	}
	readWSControl(t, conn, "ws_close", 1000)
}

func TestTunnelResponseWriteDeadline(t *testing.T) {
	// A small chunk flushes on Close, while a large one hits the socket during Write.
	for _, size := range []int{1, MaxChunkBytes} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				if err := http.NewResponseController(w).SetWriteDeadline(time.Unix(1, 0)); err != nil {
					t.Error(err)
					return
				}
				n, err := w.Write(make([]byte, size))
				var netErr net.Error
				if n != 0 || !errors.As(err, &netErr) || !netErr.Timeout() || r.Context().Err() == nil {
					t.Errorf("expired write returned (%d, %v), request context: %v", n, err, r.Context().Err())
				}
			})
			conn := wsTransportFixture(t, Config{Handler: handler})
			writeWSControl(t, conn, controlFrame{Type: "req_start", StreamID: "deadline", Method: "GET", Path: "/v1/test"})
			readWSControl(t, conn, "res_start", http.StatusOK)
			var netErr net.Error
			if _, _, err := conn.ReadMessage(); err == nil || (errors.As(err, &netErr) && netErr.Timeout()) {
				t.Errorf("expected connection to close on failed write, got %v", err)
			}
		})
	}
}

func TestTunnelWSFailuresAreIsolatedAndSanitized(t *testing.T) {
	for _, tc := range []struct {
		name    string
		handler wsHandlerFunc
		path    string
		status  int
		ready   bool
	}{
		{name: "disabled", path: "/v1/socket", status: 1008},
		{name: "invalid path", path: "http://evil.example/v1/socket", status: 1008, handler: func(context.Context, string, http.Header, TunnelWSConn) error { panic("must not run") }},
		{name: "handler error", path: "/v1/socket", status: 1011, handler: func(context.Context, string, http.Header, TunnelWSConn) error {
			return errors.New("private-secret-detail")
		}},
		{name: "handler panic", path: "/v1/socket", status: 1011, handler: func(context.Context, string, http.Header, TunnelWSConn) error { panic("private-secret-detail") }},
		{name: "message too big", path: "/v1/socket", status: 1009, ready: true, handler: func(_ context.Context, _ string, _ http.Header, conn TunnelWSConn) error {
			if err := conn.Ready(); err != nil {
				return err
			}
			return conn.WriteMessage(websocket.BinaryMessage, make([]byte, MaxWebSocketMessageBytes+1))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{}
			if tc.handler != nil {
				cfg.WSHandler = tc.handler
			}
			conn := wsTransportFixture(t, cfg)
			writeWSControl(t, conn, controlFrame{Type: "ws_open", StreamID: "bad", Path: tc.path})
			if tc.ready {
				readWSControl(t, conn, "ws_ready", 101)
			}
			frame := readWSControl(t, conn, "ws_close", tc.status)
			if frame.Error == "" || strings.Contains(frame.Error, "private-secret-detail") {
				t.Fatalf("unsafe error reason: %+v", frame)
			}
			writeWSControl(t, conn, controlFrame{Type: "req_start", StreamID: "http", Method: "GET", Path: "/healthz"})
			readWSControl(t, conn, "res_start", 204)
			readWSControl(t, conn, "res_end", 0)
		})
	}
}

func waitWSHandler(ctx context.Context, _ string, _ http.Header, conn TunnelWSConn) error {
	if err := conn.Ready(); err != nil {
		return err
	}
	<-ctx.Done()
	return ctx.Err()
}

func TestTunnelWSQueueIsBounded(t *testing.T) {
	conn := wsTransportFixture(t, Config{WSHandler: wsHandlerFunc(waitWSHandler)})
	writeWSControl(t, conn, controlFrame{Type: "ws_open", StreamID: "slow", Path: "/v1/socket"})
	readWSControl(t, conn, "ws_ready", 101)
	for range maxQueuedWSChunks + 1 {
		writeWSChunk(t, conn, "slow", 4, nil) // Empty messages also consume bounded queue slots.
	}
	frame := readWSControl(t, conn, "ws_close", 1008)
	if frame.Error != "tunnel WebSocket input buffer exceeded" {
		t.Fatalf("queue overflow reason: %+v", frame)
	}
	writeWSControl(t, conn, controlFrame{Type: "req_start", StreamID: "unblocked", Method: "GET", Path: "/healthz"})
	readWSControl(t, conn, "res_start", 204)
	readWSControl(t, conn, "res_end", 0)
}

func TestTunnelWSInvalidTextClosesOnlyItsStream(t *testing.T) {
	conn := wsTransportFixture(t, Config{WSHandler: wsHandlerFunc(waitWSHandler)})
	writeWSControl(t, conn, controlFrame{Type: "ws_open", StreamID: "invalid", Path: "/v1/socket"})
	readWSControl(t, conn, "ws_ready", 101)
	writeWSChunk(t, conn, "invalid", 3, []byte{0xff})
	readWSControl(t, conn, "ws_close", 1007)
	writeWSControl(t, conn, controlFrame{Type: "ws_open", StreamID: "valid", Path: "/v1/socket"})
	readWSControl(t, conn, "ws_ready", 101)
	writeWSControl(t, conn, controlFrame{Type: "ws_close", StreamID: "valid", Status: 1000})
	readWSControl(t, conn, "ws_close", 1000)
}

func TestTunnelHTTPAndWSShareStreamLimit(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		<-r.Context().Done()
	})
	conn := wsTransportFixture(t, Config{Handler: handler, WSHandler: wsHandlerFunc(waitWSHandler)})
	for i := range maxStreams - 1 {
		writeWSControl(t, conn, controlFrame{Type: "req_start", StreamID: fmt.Sprintf("http-%d", i), Method: "GET", Path: "/v1/hold"})
		readWSControl(t, conn, "res_start", 200)
	}
	writeWSControl(t, conn, controlFrame{Type: "ws_open", StreamID: "last", Path: "/v1/socket"})
	readWSControl(t, conn, "ws_ready", 101)
	writeWSControl(t, conn, controlFrame{Type: "ws_open", StreamID: "overflow-ws", Path: "/v1/socket"})
	readWSControl(t, conn, "ws_close", 1013)
	writeWSControl(t, conn, controlFrame{Type: "req_start", StreamID: "overflow-http", Method: "GET", Path: "/v1/hold"})
	readWSControl(t, conn, "res_start", 503)
	readWSControl(t, conn, "res_end", 0)
	writeWSControl(t, conn, controlFrame{Type: "ws_close", StreamID: "last", Status: 1000})
	readWSControl(t, conn, "ws_close", 1000)
	writeWSControl(t, conn, controlFrame{Type: "req_start", StreamID: "reused", Method: "GET", Path: "/v1/hold"})
	readWSControl(t, conn, "res_start", 200)
}

func TestTunnelWSCancelBeforeReady(t *testing.T) {
	conn := wsTransportFixture(t, Config{WSHandler: wsHandlerFunc(func(ctx context.Context, _ string, _ http.Header, _ TunnelWSConn) error {
		<-ctx.Done()
		return ctx.Err()
	})})
	writeWSControl(t, conn, controlFrame{Type: "ws_open", StreamID: "waiting", Path: "/v1/socket"})
	writeWSControl(t, conn, controlFrame{Type: "ws_close", StreamID: "waiting", Status: 1000, Error: "untrusted peer text"})
	if frame := readWSControl(t, conn, "ws_close", 1000); frame.Error != "" {
		t.Fatalf("peer close reason was echoed: %+v", frame)
	}
}

func TestTunnelRequestTargetIntegrity(t *testing.T) {
	const root = "/v1/machines/local/desktops"
	const preview = "/v1/machines/local/ports/3000/a%2Fb%20c/?name=x+y%23z%EF%BF%BD&tag=2&tag=1"
	var calls atomic.Int32
	conn := wsTransportFixture(t, Config{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.RequestURI != preview || r.URL.RequestURI() != preview {
			t.Errorf("dispatched %q as %q", r.RequestURI, r.URL.RequestURI())
		}
		w.WriteHeader(http.StatusNoContent)
	})})
	for i, target := range []string{
		root + "#/strict", root + "/strict?name=a#b", root + "/strict bad",
		root + "//strict", root + "/./strict", root + "/strict/..", root + "/%2e%2e/strict",
	} {
		id := fmt.Sprintf("invalid-%d", i)
		writeWSControl(t, conn, controlFrame{Type: "req_start", StreamID: id, Method: "POST", Path: target})
		writeWSControl(t, conn, controlFrame{Type: "req_end", StreamID: id})
		readWSControl(t, conn, "res_start", 400)
		readWSControl(t, conn, "res_end", 0)
	}
	const lossy = `{"type":"req_start","streamID":"lossy","method":"GET","path":"/v1/machines/local/desktops/s/snapshot?windowId=\ud800"}`
	if err := conn.WriteMessage(websocket.TextMessage, []byte(lossy)); err != nil {
		t.Fatal(err)
	}
	writeWSControl(t, conn, controlFrame{Type: "req_end", StreamID: "lossy"})
	readWSControl(t, conn, "res_start", 400)
	readWSControl(t, conn, "res_end", 0)
	writeWSControl(t, conn, controlFrame{Type: "req_start", StreamID: "preview", Method: "GET", Path: preview})
	writeWSControl(t, conn, controlFrame{Type: "req_end", StreamID: "preview"})
	readWSControl(t, conn, "res_start", 204)
	readWSControl(t, conn, "res_end", 0)
	if calls.Load() != 1 {
		t.Fatalf("handler called %d times, want only the original preview request", calls.Load())
	}
}

func TestTunnelRejectsAmbiguousControlFrames(t *testing.T) {
	const start = `{"type":"req_start","streamID":"one","method":"POST","path":"/v1/machines/local/desktops/strict",`
	for name, extra := range map[string]string{
		"path":     `"path":"/v1/machines/local/desktops"`,
		"alias":    `"P\u0061th":"/v1/machines/local/desktops"`,
		"method":   `"Method":"GET"`,
		"headers":  `"headers":{"Content-Digest":["original"]},"headers":null`,
		"digest":   `"headers":{"Content-Digest":["original"],"Content-Digest":["replacement"]}`,
		"encoding": "\"headers\":{\"X-Trace\":[\"\xff\"]}",
	} {
		t.Run(name, func(t *testing.T) {
			conn := wsTransportFixture(t, Config{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				t.Error("ambiguous request reached the handler")
				w.WriteHeader(http.StatusNoContent)
			})})
			if err := conn.WriteMessage(websocket.TextMessage, []byte(start+extra+"}")); err != nil {
				t.Fatal(err)
			}
			if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
				t.Fatal(err)
			}
			var closed *websocket.CloseError
			if _, _, err := conn.ReadMessage(); !errors.As(err, &closed) {
				t.Fatalf("expected malformed control to terminate the tunnel, got %v", err)
			}
		})
	}
}

func TestTunnelRouteDispatchReadyAndRefusal(t *testing.T) {
	const root = "/v1/machines/local/"
	const removed, supported = root + "desktops/session/screencast", root + "browsers/session/screencast"
	var calls atomic.Int32
	conn := wsTransportFixture(t, Config{WSHandler: wsHandlerFunc(func(ctx context.Context, path string, _ http.Header, stream TunnelWSConn) error {
		calls.Add(1)
		switch path {
		case removed:
			return &WSCloseError{Status: websocket.ClosePolicyViolation, Message: "HTTP only"}
		case supported:
			return waitWSHandler(ctx, path, nil, stream)
		default:
			return fmt.Errorf("unexpected route %q", path)
		}
	})})
	for _, frame := range []controlFrame{
		{Type: "ws_open", StreamID: "fragment", Path: supported + "#ignored"},
		{Type: "ws_open", StreamID: "method", Path: supported, Method: "POST"},
		{Type: "ws_open", StreamID: "removed", Path: removed},
	} {
		writeWSControl(t, conn, frame)
		closed := readWSControl(t, conn, "ws_close", websocket.ClosePolicyViolation)
		if closed.StreamID != frame.StreamID || frame.Path == removed && closed.Error != "HTTP only" {
			t.Fatalf("unexpected refusal: %+v", closed)
		}
	}
	writeWSControl(t, conn, controlFrame{Type: "ws_open", StreamID: "supported", Path: supported})
	readWSControl(t, conn, "ws_ready", 101)
	writeWSControl(t, conn, controlFrame{Type: "ws_close", StreamID: "supported"})
	readWSControl(t, conn, "ws_close", websocket.CloseNormalClosure)
	if calls.Load() != 2 {
		t.Fatalf("got %d WebSocket dispatches, want one per valid route", calls.Load())
	}
}
