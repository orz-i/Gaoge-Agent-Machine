package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/tunnel"
)

type memoryPreviewMessage struct {
	kind int
	data []byte
}

type memoryPreviewConn struct {
	ctx    context.Context
	cancel context.CancelFunc
	ready  chan struct{}
	once   sync.Once
	input  chan memoryPreviewMessage
	output chan memoryPreviewMessage
}

func newMemoryPreviewConn(t *testing.T) *memoryPreviewConn {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return &memoryPreviewConn{ctx: ctx, cancel: cancel, ready: make(chan struct{}), input: make(chan memoryPreviewMessage, 8), output: make(chan memoryPreviewMessage, 16)}
}

func (c *memoryPreviewConn) Ready() error {
	c.once.Do(func() { close(c.ready) })
	return nil
}

func (c *memoryPreviewConn) ReadMessage() (int, []byte, error) {
	select {
	case <-c.ctx.Done():
		return 0, nil, c.ctx.Err()
	case message := <-c.input:
		return message.kind, message.data, nil
	}
}

func (c *memoryPreviewConn) WriteMessage(kind int, data []byte) error {
	copyData := append([]byte(nil), data...)
	select {
	case <-c.ctx.Done():
		return c.ctx.Err()
	case c.output <- memoryPreviewMessage{kind: kind, data: copyData}:
		return nil
	}
}

func (c *memoryPreviewConn) Close() error { c.cancel(); return nil }

func (c *memoryPreviewConn) send(t *testing.T, kind int, data []byte) {
	t.Helper()
	select {
	case <-c.ctx.Done():
		t.Fatal("tunnel test connection is closed")
	case c.input <- memoryPreviewMessage{kind: kind, data: append([]byte(nil), data...)}:
	}
}

var _ tunnel.TunnelWSConn = (*memoryPreviewConn)(nil)

func previewPortFromAddress(t *testing.T, address string) int {
	t.Helper()
	_, rawPort, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(rawPort)
	if err != nil {
		t.Fatal(err)
	}
	return port
}

func authenticatedPreviewRequest(s *Server, method, path string, body io.Reader) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, body)
	r.Header.Set("Authorization", "Bearer "+strings.Repeat("t", 32))
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w
}

func TestPreviewPortDiscoveryLoopback(t *testing.T) {
	s := newLocalTestServer(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer upstream.Close()
	openPort := previewPortFromAddress(t, strings.TrimPrefix(upstream.URL, "http://"))
	// Adjacent ephemeral ports may belong to another parallel test process.
	// Allocate a separate port, then close its listener before probing it.
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := previewPortFromAddress(t, closed.Addr().String())
	closeServerTestResource(t, closed)
	path := fmt.Sprintf("/v1/machines/local/ports?ports=%d,%d", closedPort, openPort)
	response := authenticatedPreviewRequest(s, http.MethodGet, path, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("discovery status %d: %s", response.Code, response.Body.String())
	}
	var payload struct {
		Ports []previewPort `json:"ports"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Ports) != 1 || payload.Ports[0].Port != openPort || payload.Ports[0].Protocol != "http" {
		t.Fatalf("discovered ports = %+v, want only loopback listener %d", payload.Ports, openPort)
	}
	for _, query := range []string{"80", "1024," + strings.Repeat("3000,", 32)} {
		bad := authenticatedPreviewRequest(s, http.MethodGet, "/v1/machines/local/ports?ports="+url.QueryEscape(query), nil)
		if bad.Code != http.StatusBadRequest {
			t.Errorf("invalid query %q status = %d, want 400", query, bad.Code)
		}
	}
}

func TestPreviewHTTPProxyHeadersQueryAndPortValidation(t *testing.T) {
	s := newLocalTestServer(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Add("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'")
		w.Header().Add("Content-Security-Policy", "img-src data:; frame-ancestors https://blocked.test")
		_, err := fmt.Fprintf(w, "%s?%s", r.URL.Path, r.URL.RawQuery)
		if err != nil {
			t.Errorf("write upstream response: %v", err)
		}
	}))
	defer upstream.Close()
	port := previewPortFromAddress(t, strings.TrimPrefix(upstream.URL, "http://"))
	response := authenticatedPreviewRequest(s, http.MethodGet, fmt.Sprintf("/v1/machines/local/ports/%d/assets/main.js?version=3", port), nil)
	if response.Code != http.StatusOK || response.Body.String() != "/assets/main.js?version=3" {
		t.Fatalf("proxied response = %d %q", response.Code, response.Body.String())
	}
	if got := response.Header().Get("X-Frame-Options"); got != "" {
		t.Fatalf("X-Frame-Options survived: %q", got)
	}
	policies := response.Header().Values("Content-Security-Policy")
	if len(policies) != 2 || strings.Contains(strings.ToLower(strings.Join(policies, ";")), "frame-ancestors") || !strings.Contains(policies[0], "default-src") || !strings.Contains(policies[1], "img-src") {
		t.Fatalf("CSP policies after frame restriction removal: %q", policies)
	}
	for _, portText := range []string{"80", "1023", "65536", "not-a-port"} {
		bad := authenticatedPreviewRequest(s, http.MethodGet, "/v1/machines/local/ports/"+portText, nil)
		if bad.Code != http.StatusBadRequest {
			t.Errorf("port %q status = %d, want 400", portText, bad.Code)
		}
	}
}

func TestTunnelPreviewWebSocketProxy(t *testing.T) {
	echoURL := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		echoURL <- r.URL.RequestURI()
		upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer closeTerminalResource(conn, "preview echo fixture")
		for {
			kind, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			if err := conn.WriteMessage(kind, data); err != nil {
				return
			}
		}
	}))
	defer upstream.Close()
	port := previewPortFromAddress(t, strings.TrimPrefix(upstream.URL, "http://"))
	s := newLocalTestServer(t)
	conn := newMemoryPreviewConn(t)
	done := make(chan error, 1)
	path := fmt.Sprintf("/v1/machines/local/ports/%d/__hmr?session=hot", port)
	go func() { done <- s.HandleTunnelWS(conn.ctx, path, http.Header{"Origin": {"http://localhost"}}, conn) }()
	select {
	case <-conn.ready:
	case <-time.After(3 * time.Second):
		t.Fatal("tunnel preview did not become ready")
	}
	conn.send(t, 1, []byte("hmr-update"))
	select {
	case msg := <-conn.output:
		if msg.kind != 1 || string(msg.data) != "hmr-update" {
			t.Fatalf("echoed tunnel WebSocket message = %+v", msg)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("tunnel preview did not relay upstream echo")
	}
	select {
	case got := <-echoURL:
		if got != "/__hmr?session=hot" {
			t.Fatalf("upstream request URI = %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("upstream did not receive request")
	}
	closeServerTestResource(t, conn)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("tunnel preview handler did not stop")
	}
}

func TestTunnelPreviewRejectsPrivilegedPortBeforeReady(t *testing.T) {
	s := newLocalTestServer(t)
	conn := newMemoryPreviewConn(t)
	err := s.HandleTunnelWS(conn.ctx, "/v1/machines/local/ports/80/socket", nil, conn)
	var closeErr *tunnel.WSCloseError
	if !errors.As(err, &closeErr) || closeErr.Status != websocket.ClosePolicyViolation {
		t.Fatalf("privileged tunnel port error = %v", err)
	}
	select {
	case <-conn.ready:
		t.Fatal("invalid tunnel preview became ready")
	default:
	}
}

func TestPreviewDirectWebSocketProxyRequiresBearer(t *testing.T) {
	upgrader := websocket.Upgrader{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer closeTerminalResource(conn, "preview echo fixture")
		kind, data, err := conn.ReadMessage()
		if err == nil {
			if err := conn.WriteMessage(kind, data); err != nil {
				t.Errorf("upstream echo: %v", err)
			}
		}
	}))
	defer upstream.Close()
	port := previewPortFromAddress(t, strings.TrimPrefix(upstream.URL, "http://"))
	s := newLocalTestServer(t)
	httpServer := httptest.NewServer(s)
	defer httpServer.Close()
	endpoint := strings.Replace(httpServer.URL, "http://", "ws://", 1) + fmt.Sprintf("/v1/machines/local/ports/%d/hmr", port)
	client, response, err := websocket.DefaultDialer.Dial(endpoint, nil)
	if client != nil {
		closeServerTestResource(t, client)
	}
	if response != nil {
		defer closeServerTestResource(t, response.Body)
	}
	if err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated WebSocket response=%v err=%v", response, err)
	}
	headers := http.Header{"Authorization": {"Bearer " + strings.Repeat("t", 32)}}
	client, response, err = websocket.DefaultDialer.Dial(endpoint, headers)
	if response != nil && response.Body != nil {
		defer func() {
			if closeErr := response.Body.Close(); closeErr != nil {
				t.Errorf("close WebSocket handshake response: %v", closeErr)
			}
		}()
	}
	if err != nil {
		if response != nil {
			t.Errorf("authorized upgrade response: %v", response.Status)
		}
		t.Fatal(err)
	}
	defer closeServerTestResource(t, client)
	if err := client.WriteMessage(websocket.TextMessage, []byte("hot")); err != nil {
		t.Fatal(err)
	}
	if err := client.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	kind, data, err := client.ReadMessage()
	if err != nil || kind != websocket.TextMessage || string(data) != "hot" {
		t.Fatalf("direct WebSocket echo kind=%d data=%q err=%v", kind, data, err)
	}
}
