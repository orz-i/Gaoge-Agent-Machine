package tunnel_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/server"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/tunnel"
)

// Independent wire fixtures keep the original HTTP/SSE protocol assertions
// separate from the production encoder, including when Server imports tunnel.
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

type hubEvent struct {
	typeName string
	start    responseStart
	end      responseEnd
	chunk    []byte
	ws       controlFrame
	kind     byte
}

type mockHubConnection struct {
	ws      *websocket.Conn
	writeMu sync.Mutex
	mu      sync.Mutex
	streams map[string]chan hubEvent
	done    chan struct{}
	pongs   chan string
	err     error // Published by closing done.
}

func newMockHubConnection(ws *websocket.Conn) *mockHubConnection {
	h := &mockHubConnection{ws: ws, streams: make(map[string]chan hubEvent), done: make(chan struct{}), pongs: make(chan string, 4)}
	ws.SetPongHandler(func(data string) error {
		select {
		case h.pongs <- data:
		default:
		}
		return nil
	})
	go h.read()
	return h
}

func (h *mockHubConnection) read() {
	defer close(h.done)
	for {
		kind, data, err := h.ws.ReadMessage()
		if err != nil {
			h.err = err
			return
		}
		var event hubEvent
		var id string
		switch kind {
		case websocket.TextMessage:
			var head struct {
				Type     string `json:"type"`
				StreamID string `json:"streamID"`
			}
			if err := json.Unmarshal(data, &head); err != nil {
				h.err = err
				return
			}
			id, event.typeName = head.StreamID, head.Type
			switch head.Type {
			case "res_start":
				err = json.Unmarshal(data, &event.start)
			case "res_end":
				err = json.Unmarshal(data, &event.end)
			case "ws_ready", "ws_close":
				err = json.Unmarshal(data, &event.ws)
			default:
				err = fmt.Errorf("unexpected response control: %s", head.Type)
			}
		case websocket.BinaryMessage:
			// Parse independently of the production decoder to check the
			// frozen kind/uint16-ID-length/UTF-8-ID/payload layout.
			if len(data) < 3 || (data[0] != 2 && data[0] != 5 && data[0] != 6) {
				err = errors.New("wrong response chunk kind")
				break
			}
			n := int(binary.BigEndian.Uint16(data[1:3]))
			if n == 0 || len(data) < 3+n || len(data)-(3+n) > 65536 {
				err = errors.New("invalid response chunk length")
				break
			}
			id, event.typeName, event.chunk = string(data[3:3+n]), "res_chunk", data[3+n:]
			event.kind = data[0]
			if data[0] != 2 {
				event.typeName = "ws_message"
			}
		default:
			err = errors.New("unexpected response message kind")
		}
		if err != nil {
			h.err = err
			return
		}
		h.mu.Lock()
		ch := h.streams[id]
		h.mu.Unlock()
		if ch == nil {
			h.err = fmt.Errorf("response for unknown stream %s", id)
			return
		}
		ch <- event
	}
}

func (h *mockHubConnection) write(kind int, data []byte) error {
	h.writeMu.Lock()
	defer h.writeMu.Unlock()
	if err := h.ws.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	return h.ws.WriteMessage(kind, data)
}

func (h *mockHubConnection) control(frame controlFrame) error {
	data, err := json.Marshal(frame)
	if err != nil {
		return err
	}
	return h.write(websocket.TextMessage, data)
}

func (h *mockHubConnection) begin(id, method, path string, headers http.Header) (<-chan hubEvent, error) {
	ch := make(chan hubEvent, 256)
	h.mu.Lock()
	h.streams[id] = ch
	h.mu.Unlock()
	return ch, h.control(controlFrame{Type: "req_start", StreamID: id, Method: method, Path: path, Headers: headers})
}

func (h *mockHubConnection) body(id string, data []byte) error {
	for len(data) > 0 {
		n := min(len(data), 65536)
		frame := make([]byte, 3+len(id)+n)
		frame[0] = 1
		binary.BigEndian.PutUint16(frame[1:3], uint16(len(id)))
		copy(frame[3:], id)
		copy(frame[3+len(id):], data[:n])
		if err := h.write(websocket.BinaryMessage, frame); err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}

type hubResponse struct {
	status   int
	headers  http.Header
	body     []byte
	trailers http.Header
	errText  string
}

func receiveResponse(ctx context.Context, ch <-chan hubEvent, h *mockHubConnection) (hubResponse, error) {
	var out hubResponse
	for {
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case <-h.done:
			return out, h.err
		case event := <-ch:
			switch event.typeName {
			case "res_start":
				if out.status != 0 {
					return out, errors.New("duplicate res_start")
				}
				out.status, out.headers = event.start.Status, event.start.Headers
			case "res_chunk":
				if out.status == 0 {
					return out, errors.New("chunk arrived before res_start")
				}
				out.body = append(out.body, event.chunk...)
			case "res_end":
				if out.status == 0 {
					return out, errors.New("res_end arrived before res_start")
				}
				out.trailers, out.errText = event.end.Trailers, event.end.Error
				return out, nil
			}
		}
	}
}

type mockHub struct {
	http        *httptest.Server
	connections chan *mockHubConnection
	pairCount   atomic.Int32
}

func newMockHub(t *testing.T) *mockHub {
	t.Helper()
	h := &mockHub{connections: make(chan *mockHubConnection, 8)}
	var mu sync.Mutex
	var conns []*websocket.Conn
	h.http = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/machines/tunnel/pair":
			h.pairCount.Add(1)
			var request struct {
				OperationRevision int                     `json:"operationRevision"`
				PairingToken      string                  `json:"pairingToken"`
				Name              string                  `json:"name"`
				Hostname          string                  `json:"hostname"`
				Backends          []string                `json:"backends"`
				Machines          []tunnel.PairingMachine `json:"machines"`
			}
			decoder := json.NewDecoder(r.Body)
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&request); err != nil || r.Method != "POST" || request.OperationRevision != v1.OperationWireRevision || request.PairingToken != "pair-secret" || request.Name != "home NAS" || request.Hostname == "" || !reflect.DeepEqual(request.Backends, []string{"local"}) || !reflect.DeepEqual(request.Machines, []tunnel.PairingMachine{{ID: "local", Backend: "local", State: "running", Terminal: true}}) {
				t.Errorf("incorrect frozen pairing request: %+v, %v", request, err)
				http.Error(w, "bad pairing request", 400)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(201)
			if _, err := io.WriteString(w, `{"data":{"nodePublicID":"machnode_test","tunnelToken":"tunnel-secret","tunnelPath":"/api/v1/machines/tunnel/connect"}}`); err != nil {
				t.Error(err)
			}
		case "/api/v1/machines/tunnel/connect":
			if r.Header.Get(v1.OperationRevisionHeader) != strconv.Itoa(v1.OperationWireRevision) || r.Header.Get("Authorization") != "Bearer tunnel-secret" || r.Header.Get("X-GAM-Node-ID") != "machnode_test" {
				t.Error("tunnel authentication headers do not match frozen protocol")
				http.Error(w, "bad credentials", http.StatusUnauthorized)
				return
			}
			upgrader := websocket.Upgrader{}
			ws, err := upgrader.Upgrade(w, r, nil)
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			conns = append(conns, ws)
			mu.Unlock()
			h.connections <- newMockHubConnection(ws)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(func() {
		h.http.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, ws := range conns {
			if err := ws.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				t.Error(err)
			}
		}
	})
	return h
}

func (h *mockHub) next(t *testing.T, ctx context.Context) *mockHubConnection {
	t.Helper()
	select {
	case c := <-h.connections:
		return c
	case <-ctx.Done():
		t.Fatal("waiting for tunnel connection: ", ctx.Err())
		return nil
	}
}

type runningTunnel struct {
	cancel context.CancelFunc
	done   chan struct{}
	err    error
}

func startTestTunnel(t *testing.T, ctx context.Context, cfg tunnel.Config) *runningTunnel {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	r := &runningTunnel{cancel: cancel, done: make(chan struct{})}
	go func() { r.err = tunnel.Run(ctx, cfg); close(r.done) }()
	t.Cleanup(func() { r.stop(t) })
	return r
}

func (r *runningTunnel) stop(t *testing.T) {
	t.Helper()
	r.cancel()
	select {
	case <-r.done:
		if r.err != nil {
			t.Error("tunnel shutdown: ", r.err)
		}
	case <-time.After(5 * time.Second):
		t.Error("tunnel did not stop after cancellation")
	}
}

func hubGET(ctx context.Context, h *mockHubConnection, id, path string) (hubResponse, error) {
	ch, err := h.begin(id, "GET", path, http.Header{"authorization": {"Bearer untrusted-upstream-token"}})
	if err != nil {
		return hubResponse{}, err
	}
	if err := h.control(controlFrame{Type: "req_end", StreamID: id}); err != nil {
		return hubResponse{}, err
	}
	return receiveResponse(ctx, ch, h)
}

func TestReverseTunnelEndToEnd(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	hub := newMockHub(t)
	credentials, err := tunnel.PairWithCapabilities(ctx, hub.http.URL, "pair-secret", "home NAS", false, tunnel.Capabilities{
		Backends: []string{"local"},
		Machines: []tunnel.PairingMachine{{ID: "local", Backend: "local", State: "running", Terminal: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "credentials.json")
	if err := tunnel.SaveCredentials(file, credentials); err != nil {
		t.Fatal(err)
	}
	loaded, err := tunnel.LoadCredentials(file)
	if err != nil || loaded != credentials {
		t.Fatalf("persisted credentials: %+v, %v", loaded, err)
	}
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := platform.CheckPrivateFile(f); err != nil {
		t.Error("credential privacy: ", err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	workspace, stateDir := t.TempDir(), filepath.Join(t.TempDir(), "state")
	worker, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	localToken := strings.Repeat("l", 64)
	service, err := server.New(server.Config{Token: localToken, Workspace: workspace, StateDir: stateDir, WorkerPath: worker})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := service.Close(); err != nil {
			t.Error(err)
		}
	})
	cancelStarted := make(chan context.Context, 4)
	liveRelease := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(liveRelease) }) })
	consumedUpload := make(chan struct{}, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+localToken {
			t.Error("local authentication was not injected")
		}
		switch r.URL.Path {
		case "/v1/test/trailers":
			w.Header().Set("Trailer", "Gam-Error, X-Trace")
			if _, err := io.WriteString(w, "partial"); err != nil {
				t.Error(err)
			}
			w.Header().Set("Gam-Error", "download_failed")
			w.Header().Set("X-Trace", "trace-value")
			w.Header().Set(http.TrailerPrefix+"X-Late", "late-value")
		case "/v1/test/cancel":
			cancelStarted <- r.Context()
			<-r.Context().Done()
		case "/v1/test/live":
			if _, err := io.WriteString(w, "first"); err != nil {
				t.Error(err)
			}
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Error(err)
			}
			select {
			case <-liveRelease:
				if _, err := io.WriteString(w, "last"); err != nil {
					t.Error(err)
				}
			case <-r.Context().Done():
			}
		case "/v1/test/upload":
			buf := make([]byte, 1024)
			if _, err := io.ReadFull(r.Body, buf); err != nil {
				t.Error(err)
				return
			}
			consumedUpload <- struct{}{}
			if _, err := io.Copy(io.Discard, r.Body); err != nil {
				t.Error(err)
			}
			w.WriteHeader(204)
		case "/v1/test/panic":
			panic("secret panic detail")
		default:
			service.ServeHTTP(w, r)
		}
	})
	cfg := tunnel.Config{Credentials: loaded, Handler: handler, LocalServerToken: localToken}
	runner := startTestTunnel(t, ctx, cfg)
	h := hub.next(t, ctx)

	t.Run("healthz probe succeeds over tunnel", func(t *testing.T) {
		response, err := hubGET(ctx, h, "healthz", "/healthz")
		if err != nil || response.status != 200 || response.errText != "" || !strings.Contains(string(response.body), `"ok"`) {
			t.Fatalf("healthz over tunnel: status=%d err=%v errText=%q body=%s", response.status, err, response.errText, response.body)
		}
	})

	t.Run("concurrent authenticated HTTP requests", func(t *testing.T) {
		var wg sync.WaitGroup
		failures := make(chan error, 24)
		for i := range 24 {
			wg.Go(func() {
				response, err := hubGET(ctx, h, fmt.Sprintf("request-%d", i), "/v1/machines")
				var machines []v1.Machine
				if err == nil {
					err = json.Unmarshal(response.body, &machines)
				}
				if err != nil || response.status != 200 || response.errText != "" || len(machines) != 1 || machines[0].ID != "local" {
					failures <- fmt.Errorf("concurrent response: status=%d err=%w body=%s", response.status, err, response.body)
				}
			})
		}
		wg.Wait()
		close(failures)
		for err := range failures {
			t.Error(err)
		}
	})

	t.Run("multi-megabyte simultaneous upload and download", func(t *testing.T) {
		payload := bytes.Repeat([]byte("streaming GAM data\x00"), (20<<20)/19+1)
		if err := os.WriteFile(filepath.Join(workspace, "download.bin"), payload, 0o600); err != nil {
			t.Fatal(err)
		}
		upload, err := h.begin("upload", "PUT", "/v1/machines/local/file?path=upload.bin", http.Header{"Content-Length": {strconv.Itoa(len(payload))}})
		if err != nil {
			t.Fatal(err)
		}
		if err := h.body("upload", payload[:1<<20]); err != nil {
			t.Fatal(err)
		}
		type downloadResult struct {
			response hubResponse
			err      error
		}
		downloadDone := make(chan downloadResult, 1)
		go func() {
			response, err := hubGET(ctx, h, "download", "/v1/machines/local/file?path=download.bin")
			downloadDone <- downloadResult{response, err}
		}()
		if err := h.body("upload", payload[1<<20:]); err != nil {
			t.Fatal(err)
		}
		if err := h.control(controlFrame{Type: "req_end", StreamID: "upload"}); err != nil {
			t.Fatal(err)
		}
		response, err := receiveResponse(ctx, upload, h)
		var transfer v1.Transfer
		if err != nil || json.Unmarshal(response.body, &transfer) != nil || response.status != 200 || transfer.Bytes != int64(len(payload)) || response.errText != "" {
			t.Fatalf("large upload: status=%d bytes=%d err=%v (%s)", response.status, transfer.Bytes, err, response.errText)
		}
		result := <-downloadDone
		if result.err != nil || result.response.status != 200 || !bytes.Equal(result.response.body, payload) || result.response.errText != "" || result.response.trailers.Get("Gam-Error") != "" {
			t.Fatalf("large download: status=%d length=%d error=%v", result.response.status, len(result.response.body), result.err)
		}
		data, err := os.ReadFile(filepath.Join(workspace, "upload.bin"))
		if err != nil || !bytes.Equal(data, payload) {
			t.Fatal("streamed upload was not published intact: ", err)
		}
	})

	t.Run("streaming starts before handler completion", func(t *testing.T) {
		ch, err := h.begin("live", "GET", "/v1/test/live", nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, kind := range []string{"res_start", "res_chunk"} {
			select {
			case event := <-ch:
				if event.typeName != kind || (kind == "res_chunk" && string(event.chunk) != "first") {
					t.Fatalf("incremental response: %+v", event)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
		if response, err := hubGET(ctx, h, "while-live", "/v1/machines"); err != nil || response.status != 200 {
			t.Fatalf("other stream blocked by live handler: %+v %v", response, err)
		}
		releaseOnce.Do(func() { close(liveRelease) })
		select {
		case event := <-ch:
			if event.typeName != "res_chunk" || string(event.chunk) != "last" {
				t.Fatalf("live final chunk: %+v", event)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		select {
		case event := <-ch:
			if event.typeName != "res_end" || event.end.Error != "" {
				t.Fatalf("live completion: %+v", event)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		ch, err = h.begin("incremental-upload", "POST", "/v1/test/upload", nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.body("incremental-upload", make([]byte, 2048)); err != nil {
			t.Fatal(err)
		}
		select {
		case <-consumedUpload:
		case <-ctx.Done():
			t.Fatal("request body was buffered until req_end")
		}
		if err := h.control(controlFrame{Type: "req_end", StreamID: "incremental-upload"}); err != nil {
			t.Fatal(err)
		}
		if response, err := receiveResponse(ctx, ch, h); err != nil || response.status != 204 {
			t.Fatalf("incremental upload: %+v %v", response, err)
		}
	})

	t.Run("trailers and panic recovery", func(t *testing.T) {
		response, err := hubGET(ctx, h, "trailers", "/v1/test/trailers")
		if err != nil || response.status != 200 || string(response.body) != "partial" || response.trailers.Get("Gam-Error") != "download_failed" || response.trailers.Get("X-Trace") != "trace-value" || response.trailers.Get("X-Late") != "late-value" || response.headers.Get("Gam-Error") != "" {
			t.Fatalf("trailers: %+v %v", response, err)
		}
		response, err = hubGET(ctx, h, "panic", "/v1/test/panic")
		if err != nil || response.status != 500 || response.errText != "tunnel HTTP handler panicked" {
			t.Fatalf("panic response: %+v %v", response, err)
		}
	})

	t.Run("cancel while handler is not reading body", func(t *testing.T) {
		ch, err := h.begin("cancel", "POST", "/v1/test/cancel", nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.body("cancel", make([]byte, 65536)); err != nil {
			t.Fatal(err)
		}
		select {
		case <-cancelStarted:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if err := h.control(controlFrame{Type: "req_cancel", StreamID: "cancel"}); err != nil {
			t.Fatal(err)
		}
		response, err := receiveResponse(ctx, ch, h)
		if err != nil || response.errText != context.Canceled.Error() {
			t.Fatalf("cancel response: %+v %v", response, err)
		}
		if response, err := hubGET(ctx, h, "after-cancel", "/v1/machines"); err != nil || response.status != 200 {
			t.Fatalf("cancel affected other streams: %+v %v", response, err)
		}
	})

	t.Run("ping pong", func(t *testing.T) {
		if err := h.write(websocket.PingMessage, []byte("probe")); err != nil {
			t.Fatal(err)
		}
		select {
		case data := <-h.pongs:
			if data != "probe" {
				t.Fatalf("pong = %q", data)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	})

	t.Run("disconnect cancels streams and reconnects", func(t *testing.T) {
		if _, err := h.begin("disconnect", "POST", "/v1/test/cancel", nil); err != nil {
			t.Fatal(err)
		}
		var active context.Context
		select {
		case active = <-cancelStarted:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		if err := h.ws.Close(); err != nil {
			t.Fatal(err)
		}
		select {
		case <-active.Done():
		case <-ctx.Done():
			t.Fatal("disconnect did not cancel active handler")
		}
		h = hub.next(t, ctx)
		if response, err := hubGET(ctx, h, "after-reconnect", "/v1/machines"); err != nil || response.status != 200 {
			t.Fatalf("reconnected request: %+v %v", response, err)
		}
	})

	t.Run("restart with saved credentials without pairing", func(t *testing.T) {
		runner.stop(t)
		cfg.Credentials, err = tunnel.LoadCredentials(file)
		if err != nil {
			t.Fatal(err)
		}
		startTestTunnel(t, ctx, cfg)
		h = hub.next(t, ctx)
		if response, err := hubGET(ctx, h, "after-restart", "/v1/machines"); err != nil || response.status != 200 || hub.pairCount.Load() != 1 {
			t.Fatalf("saved credential restart: %+v %v pairs=%d", response, err, hub.pairCount.Load())
		}
	})
}

func TestTunnelStateTransitionsFollowHandshakeAndReconnect(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	hub := newMockHub(t)
	service := newDuplexService(t)
	states := make(chan v1.TunnelState, 16)
	cfg := duplexConfig(hub, service)
	cfg.OnStateChange = func(state v1.TunnelState) { states <- state }
	runner := startTestTunnel(t, ctx, cfg)
	waitState := func(want v1.TunnelState) {
		t.Helper()
		deadline := time.NewTimer(5 * time.Second)
		defer deadline.Stop()
		for {
			select {
			case state := <-states:
				if state == want {
					return
				}
			case <-deadline.C:
				t.Fatalf("did not observe tunnel state %q", want)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
	}
	waitState(v1.TunnelConnecting)
	waitState(v1.TunnelConnected)
	h := hub.next(t, ctx)
	if err := h.ws.Close(); err != nil {
		t.Fatal(err)
	}
	waitState(v1.TunnelDisconnected)
	waitState(v1.TunnelConnecting)
	waitState(v1.TunnelConnected)
	hub.next(t, ctx)
	runner.cancel()
	select {
	case <-runner.done:
	case <-ctx.Done():
		t.Fatal("tunnel did not stop")
	}
	waitState(v1.TunnelStopped)
}
