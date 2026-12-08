package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

type fakeBrowserScreencaster struct {
	mu          sync.Mutex
	owner       string
	mouseEvents int
	keyEvents   int
	navigations []string
}

func (*fakeBrowserScreencaster) Close() error { return nil }

func (b *fakeBrowserScreencaster) ControlOwner() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.owner == "" {
		return "agent"
	}
	return b.owner
}

func (b *fakeBrowserScreencaster) SetControlOwner(owner string) error {
	if owner != "agent" && owner != "manual" {
		return errors.New("invalid owner")
	}
	b.mu.Lock()
	b.owner = owner
	b.mu.Unlock()
	return nil
}

func (*fakeBrowserScreencaster) Page(context.Context) (machine.BrowserPage, error) {
	return machine.BrowserPage{URL: "https://allowed.example/page", Title: "Fixture"}, nil
}

func (b *fakeBrowserScreencaster) PageInfo(ctx context.Context) (machine.BrowserPage, error) {
	return b.Page(ctx)
}

func (*fakeBrowserScreencaster) Navigate(context.Context, string) error { return nil }
func (*fakeBrowserScreencaster) Click(context.Context, string) error    { return nil }
func (*fakeBrowserScreencaster) Fill(context.Context, string, string) error {
	return nil
}

func (b *fakeBrowserScreencaster) ManualNavigate(_ context.Context, rawURL string) error {
	if b.ControlOwner() != "manual" {
		return machine.ErrManualControl
	}
	b.mu.Lock()
	b.navigations = append(b.navigations, rawURL)
	b.mu.Unlock()
	return nil
}

func (b *fakeBrowserScreencaster) ManualMouse(_ context.Context, _ string, _, _ float64, _ string, _, _ float64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.owner != "manual" {
		return errors.New("manual control is not active")
	}
	b.mouseEvents++
	return nil
}

func (b *fakeBrowserScreencaster) ManualKey(_ context.Context, _, _, _ string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.owner != "manual" {
		return errors.New("manual control is not active")
	}
	b.keyEvents++
	return nil
}

func (*fakeBrowserScreencaster) Screenshot(context.Context) ([]byte, error) {
	return []byte("png"), nil
}

func (*fakeBrowserScreencaster) StartScreencast(ctx context.Context, _ int, _, _ int, onFrame func([]byte, int, int) error) error {
	if err := onFrame([]byte("fake-jpeg"), 1280, 800); err != nil {
		return err
	}
	<-ctx.Done()
	return ctx.Err()
}

func testBrowserSession(s *Server, browserID string, browser *fakeBrowserScreencaster) *computerSession {
	ctx, cancel := context.WithCancel(s.ctx)
	c := &computerSession{info: v1.ComputerSession{ID: browserID, MachineID: "local", Kind: "browser"}, ctx: ctx, cancel: cancel, browser: browser}
	s.computerMu.Lock()
	s.computers[browserID] = c
	s.computerMu.Unlock()
	return c
}

func TestTunnelBrowserScreencastAndManualTakeover(t *testing.T) {
	s := newLocalTestServer(t)
	fake := &fakeBrowserScreencaster{}
	c := testBrowserSession(s, "browser-test", fake)
	t.Cleanup(func() { c.cancel() })
	s.browserOrigins["https://allowed.example"] = true
	conn := newMemoryPreviewConn(t)
	done := make(chan error, 1)
	go func() {
		done <- s.HandleTunnelWS(conn.ctx, "/v1/machines/local/browsers/browser-test/screencast", nil, conn)
	}()
	select {
	case <-conn.ready:
	case <-time.After(3 * time.Second):
		t.Fatal("browser tunnel was not ready")
	}
	state := readBrowserSocketMessage(t, conn)
	if state["type"] != "state" || state["controlOwner"] != "agent" {
		t.Fatalf("initial screencast state: %v", state)
	}
	frame := readBrowserSocketMessage(t, conn)
	if frame["type"] != "frame" || frame["data"] != "ZmFrZS1qcGVn" || frame["width"] != float64(1280) || frame["height"] != float64(800) {
		t.Fatalf("screencast frame: %v", frame)
	}
	conn.sendJSON(t, map[string]any{"type": "mouse", "action": "click", "x": 10, "y": 20})
	rejected := readBrowserSocketMessage(t, conn)
	if rejected["type"] != "error" {
		t.Fatalf("agent-owned manual input result: %v", rejected)
	}
	conn.sendJSON(t, map[string]any{"type": "control", "owner": "manual"})
	state = readBrowserSocketMessage(t, conn)
	if state["type"] != "state" || state["controlOwner"] != "manual" {
		t.Fatalf("takeover state: %v", state)
	}
	conn.sendJSON(t, map[string]any{"type": "mouse", "action": "click", "x": 10, "y": 20, "button": "left"})
	state = readBrowserSocketMessage(t, conn)
	if state["type"] != "state" {
		t.Fatalf("manual mouse result: %v", state)
	}
	conn.sendJSON(t, map[string]any{"type": "navigate", "url": "https://blocked.example"})
	rejected = readBrowserSocketMessage(t, conn)
	if rejected["type"] != "error" {
		t.Fatalf("disallowed manual navigation result: %v", rejected)
	}
	conn.sendJSON(t, map[string]any{"type": "navigate", "url": "https://allowed.example/next"})
	state = readBrowserSocketMessage(t, conn)
	if state["type"] != "state" {
		t.Fatalf("allowed manual navigation result: %v", state)
	}
	fake.mu.Lock()
	mouseEvents, navigations := fake.mouseEvents, append([]string(nil), fake.navigations...)
	fake.mu.Unlock()
	if mouseEvents != 1 || len(navigations) != 1 || navigations[0] != "https://allowed.example/next" {
		t.Fatalf("manual input dispatch: mouse=%d navigation=%v", mouseEvents, navigations)
	}
	closeServerTestResource(t, conn)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("browser screencast tunnel did not stop")
	}
}

func readBrowserSocketMessage(t *testing.T, conn *memoryPreviewConn) map[string]any {
	t.Helper()
	select {
	case message := <-conn.output:
		if message.kind != websocket.TextMessage {
			t.Fatalf("browser tunnel message kind %d", message.kind)
		}
		var payload map[string]any
		if err := json.Unmarshal(message.data, &payload); err != nil {
			t.Fatal(err)
		}
		return payload
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for browser socket message")
		return nil
	}
}

func (c *memoryPreviewConn) sendJSON(t *testing.T, value any) {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	c.send(t, websocket.TextMessage, data)
}

func TestBrowserListAndControlHTTP(t *testing.T) {
	s := newLocalTestServer(t)
	fake := &fakeBrowserScreencaster{}
	c := testBrowserSession(s, "browser-http", fake)
	t.Cleanup(func() { c.cancel() })
	list := authenticatedPreviewRequest(s, http.MethodGet, "/v1/machines/local/browsers", nil)
	if list.Code != http.StatusOK {
		t.Fatalf("browser list status %d: %s", list.Code, list.Body.String())
	}
	var payload struct {
		Browsers []struct {
			ID           string `json:"id"`
			URL          string `json:"url"`
			Title        string `json:"title"`
			ControlOwner string `json:"controlOwner"`
		} `json:"browsers"`
	}
	if err := json.Unmarshal(list.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Browsers) != 1 || payload.Browsers[0].ID != "browser-http" || payload.Browsers[0].URL != "https://allowed.example/page" || payload.Browsers[0].Title != "Fixture" || payload.Browsers[0].ControlOwner != "agent" {
		t.Fatalf("browser listing: %+v", payload.Browsers)
	}
	response := authenticatedPreviewRequest(s, http.MethodPost, "/v1/machines/local/browsers/browser-http/control", strings.NewReader(`{"owner":"manual"}`))
	if response.Code != http.StatusOK {
		t.Fatalf("control status %d: %s", response.Code, response.Body.String())
	}
	var result struct {
		ID           string `json:"id"`
		ControlOwner string `json:"controlOwner"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.ID != "browser-http" || result.ControlOwner != "manual" || fake.ControlOwner() != "manual" {
		t.Fatalf("control response/state = %+v owner=%q", result, fake.ControlOwner())
	}
}

func TestDirectBrowserScreencastWebSocket(t *testing.T) {
	s := newLocalTestServer(t)
	fake := &fakeBrowserScreencaster{}
	c := testBrowserSession(s, "browser-direct", fake)
	t.Cleanup(func() { c.cancel() })
	httpServer := httptest.NewServer(s)
	defer httpServer.Close()
	endpoint := strings.Replace(httpServer.URL, "http://", "ws://", 1) + "/v1/machines/local/browsers/browser-direct/screencast"
	headers := http.Header{"Authorization": {"Bearer " + strings.Repeat("t", 32)}}
	conn, response, err := websocket.DefaultDialer.Dial(endpoint, headers)
	if response != nil && response.Body != nil {
		defer func() {
			if closeErr := response.Body.Close(); closeErr != nil {
				t.Errorf("close browser WebSocket handshake response: %v", closeErr)
			}
		}()
	}
	if err != nil {
		t.Fatalf("direct browser screencast upgrade: response=%v err=%v", response, err)
	}
	defer closeServerTestResource(t, conn)
	for _, expected := range []string{"state", "frame"} {
		if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		var message map[string]any
		if err := conn.ReadJSON(&message); err != nil {
			t.Fatal(err)
		}
		if message["type"] != expected {
			t.Fatalf("direct browser message = %v, want %s", message, expected)
		}
	}
}
