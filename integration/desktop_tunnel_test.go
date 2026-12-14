package integration

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/connectstate"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/tunnel"
)

// Only the Hub is a fixture. The external gam connect process owns both the
// outbound WebSocket and the local API, including the real tunnel.Run loop.
// Pre-seed private credentials instead of pairing with a production Hub.
func startDesktopConnect(t *testing.T, binary string, args []string) (*serviceProcess, string, *desktopHub) {
	t.Helper()
	root := privateTempDir(t)
	state := filepath.Join(root, "state")
	creds := tunnel.Credentials{NodePublicID: "desktop-" + rand.Text(), TunnelToken: rand.Text(), TunnelPath: "/api/v1/machines/tunnel/connect"}
	ready := make(chan *websocket.Conn, 1)
	var connected atomic.Bool
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != creds.TunnelPath || r.Header.Get("Authorization") != "Bearer "+creds.TunnelToken || r.Header.Get("X-GAM-Node-ID") != creds.NodePublicID {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var upgrader websocket.Upgrader
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		if connected.Swap(true) {
			closeTestResource(t, conn)
			t.Error("unexpected tunnel reconnect")
			return
		}
		ready <- conn
	}))
	t.Cleanup(hub.Close)
	creds.ServerURL = hub.URL
	if err := tunnel.SaveCredentials(filepath.Join(state, "tunnel-credentials.json"), creds); err != nil {
		t.Fatal(err)
	}
	args = append(append([]string{"connect"}, computerWorkspaceArgs(t, root)...), args...)
	var token string
	p := startServiceCommand(t, binary, args, "http", "local API: ", func(base string) (*client.Client, error) {
		var err error
		token, err = connectstate.LoadToken(state)
		if err != nil {
			return nil, err
		}
		return client.New(base, token)
	})
	select {
	case ws := <-ready:
		h := &desktopHub{ws: ws, pending: make(map[string]*desktopResponse), closed: make(chan struct{})}
		go h.receive()
		t.Cleanup(func() {
			p.stop(t)
			closeTestResource(t, ws)
			<-h.closed
		})
		return p, token, h
	case <-time.After(10 * time.Second):
		t.Fatal("gam connect did not establish the reverse tunnel")
		return nil, "", nil
	}
}

type desktopHub struct {
	ws         *websocket.Conn
	mu         sync.Mutex // Serialize WebSocket writes and pending stream registration.
	next       int
	pending    map[string]*desktopResponse
	closed     chan struct{}
	dropAction atomic.Bool
	actions    atomic.Int32
}

type desktopResponse struct {
	id       string
	status   int
	header   http.Header
	body     bytes.Buffer
	done     chan struct{}
	canceled atomic.Bool
}

// A separate read loop allows a signed takeover to cross the same WebSocket
// while a previous action is still in flight. A broken link is never retried.
func (h *desktopHub) receive() {
	defer close(h.closed)
	for {
		kind, data, err := h.ws.ReadMessage()
		if err != nil {
			return
		}
		var frame struct {
			Type, StreamID, Error string
			Status                int
			Headers, Trailers     http.Header
		}
		if kind == websocket.BinaryMessage {
			if len(data) < 3 || data[0] != 2 {
				return
			}
			end := 3 + int(binary.BigEndian.Uint16(data[1:]))
			if end > len(data) {
				return
			}
			frame.Type, frame.StreamID, data = "body", string(data[3:end]), data[end:]
		} else if json.Unmarshal(data, &frame) != nil || len(frame.Trailers) > 0 {
			return
		}
		h.mu.Lock()
		res := h.pending[frame.StreamID]
		if frame.Type == "res_end" || frame.Type == "ws_close" {
			delete(h.pending, frame.StreamID)
		}
		h.mu.Unlock()
		if res == nil || frame.Type != "ws_close" && frame.Error != "" && !res.canceled.Load() {
			return
		}
		switch {
		case frame.Type == "res_start" && res.status == 0 && frame.Status >= 200:
			res.status, res.header = frame.Status, frame.Headers
		case kind == websocket.BinaryMessage && res.status != 0 && res.body.Len()+len(data) <= v1.MaxScreenshotBytes:
			res.body.Write(data)
		case frame.Type == "res_end" && res.status != 0:
			close(res.done)
		case frame.Type == "ws_close" && res.status == 0 && frame.Error == "desktop screencast is unavailable":
			res.status = frame.Status
			close(res.done)
		default:
			return
		}
	}
}

func (h *desktopHub) send(kind, method, path string, headers http.Header, body []byte, res *desktopResponse) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.next++
	id := strconv.Itoa(h.next)
	res.id = id
	h.pending[id] = res
	if err := h.ws.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	if err := h.ws.WriteJSON(map[string]any{"type": kind, "streamID": id, "method": method, "path": path, "headers": headers}); err != nil || kind == "ws_open" {
		return err
	}
	if len(body) > 0 {
		prefix := binary.BigEndian.AppendUint16([]byte{1}, uint16(len(id)))
		if err := h.ws.WriteMessage(websocket.BinaryMessage, append(append(prefix, id...), body...)); err != nil {
			return err
		}
	}
	return h.ws.WriteJSON(map[string]string{"type": "req_end", "streamID": id})
}

func (s *strictEditor) rejectScreencast(t *testing.T) {
	t.Helper()
	path := v1.Prefix + "/machines/" + s.ID + "/desktops/" + s.state.ID + "/screencast"
	headers := http.Header{"Authorization": {"Bearer " + s.ep.token}}
	if h := s.ep.hub; h != nil {
		res := &desktopResponse{done: make(chan struct{})}
		if err := h.send("ws_open", "GET", path, headers, nil, res); err != nil {
			t.Fatal(err)
		}
		select {
		case <-res.done:
			if res.status != websocket.ClosePolicyViolation {
				t.Fatalf("unexpected tunnel WS status %d", res.status)
			}
		case <-h.closed:
			t.Fatal("expected ws_close before any ws_ready on strict desktop")
		case <-time.After(5 * time.Second):
			t.Fatal("tunnel did not reject strict desktop WS")
		}
		return
	}
	conn, response, err := websocket.DefaultDialer.DialContext(s.ctx, "ws"+strings.TrimPrefix(s.ep.url, "http")+path, headers)
	if response != nil {
		defer closeTestResource(t, response.Body)
	}
	if conn != nil {
		defer closeTestResource(t, conn)
	}
	if conn != nil || !errors.Is(err, websocket.ErrBadHandshake) || response == nil || response.StatusCode != http.StatusConflict {
		t.Fatalf("expected direct WS rejection before upgrade: %v", err)
	}
}

func (h *desktopHub) cancel(res *desktopResponse) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	res.canceled.Store(true)
	if err := h.ws.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	return h.ws.WriteJSON(map[string]string{"type": "req_cancel", "streamID": res.id})
}

func (h *desktopHub) edge(t *testing.T, mid string) desktopEndpoint {
	t.Helper()
	base := v1.Prefix + "/machines/" + mid + "/desktops"
	token := rand.Text()
	edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token || r.URL.Path != base && !strings.HasPrefix(r.URL.Path, base+"/") {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		action := strings.HasSuffix(r.URL.Path, "/actions")
		if action {
			h.actions.Add(1)
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, tunnel.MaxChunkBytes))
		if err != nil {
			t.Error(err)
			panic(http.ErrAbortHandler)
		}
		res := &desktopResponse{done: make(chan struct{})}
		if err := h.send("req_start", r.Method, r.RequestURI, r.Header, body, res); err != nil {
			t.Error(err)
			panic(http.ErrAbortHandler)
		}
		select {
		case <-res.done:
		case <-h.closed:
			t.Error("unexpected tunnel disconnect or invalid response frame")
			panic(http.ErrAbortHandler)
		case <-r.Context().Done():
			if err := h.cancel(res); err != nil {
				t.Error(err)
			}
			return
		}
		if action && h.dropAction.Swap(false) {
			if res.status != 200 {
				t.Errorf("expected a committed action before reply loss, got HTTP %d", res.status)
			}
			panic(http.ErrAbortHandler)
		}
		for k, values := range res.header {
			w.Header()[k] = values
		}
		w.WriteHeader(res.status)
		if _, err := res.body.WriteTo(w); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(edge.Close)
	sdk, err := client.New(edge.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sdk.Close)
	return desktopEndpoint{sdk: sdk, url: edge.URL, token: token, hub: h}
}
