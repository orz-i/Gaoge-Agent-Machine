package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

type liveFakeBrowser struct {
	mu          sync.Mutex
	owner       string
	mouseEvents int
	keyEvents   int
	navigations []string
	epoch       uint64
	needed      bool
	viewport    v1.BrowserViewport
	url         string
	pageText    string
	closeErr    error
	subs        map[*liveBrowserSubscription]struct{}
	pasted      []string
	history     []string
	lastKey     browserSocketCommand
	lastMouse   browserSocketCommand
}

func (b *liveFakeBrowser) Close() error { return b.closeErr }

func (b *liveFakeBrowser) ControlOwner() string {
	_, _, owner, _, _, _ := b.CachedState()
	return owner
}

func (b *liveFakeBrowser) Page(context.Context) (machine.BrowserPage, error) {
	u, title, _, _, _, _ := b.CachedState()
	return machine.BrowserPage{URL: u, Title: title, Text: b.pageText}, nil
}

func (b *liveFakeBrowser) ManualNavigate(_ context.Context, rawURL string) error {
	if b.ControlOwner() != "manual" {
		return machine.ErrManualControl
	}
	b.mu.Lock()
	b.navigations = append(b.navigations, rawURL)
	b.mu.Unlock()
	return nil
}

func (*liveFakeBrowser) Screenshot(context.Context) ([]byte, error) {
	return []byte("png"), nil
}

func (*liveFakeBrowser) StartScreencast(ctx context.Context, _ int, _, _ int, onFrame func([]byte, int, int) error) error {
	if err := onFrame([]byte("fake-jpeg"), 1280, 800); err != nil {
		return err
	}
	<-ctx.Done()
	return ctx.Err()
}

func testBrowserSession(s *Server, browserID string, browser browserSurface) *computerSession {
	ctx, cancel := context.WithCancel(s.ctx)
	c := &computerSession{info: v1.ComputerSession{ID: browserID, MachineID: "local", Kind: "browser"}, ctx: ctx, cancel: cancel, browser: browser}
	s.computerMu.Lock()
	s.computers[browserID] = c
	s.computerMu.Unlock()
	return c
}

type liveBrowserSubscription struct {
	gestures chan v1.BrowserGesture
	states   chan struct{}
}

func (b *liveFakeBrowser) stateLocked() (string, string, string, uint64, bool, v1.BrowserViewport) {
	owner := b.owner
	if owner == "" {
		owner = "agent"
	}
	epoch := b.epoch
	if epoch == 0 {
		epoch = 1
	}
	viewport := b.viewport
	if viewport.Width == 0 {
		viewport = v1.BrowserViewport{Width: 1280, Height: 800}
	}
	u := b.url
	if u == "" {
		u = "about:blank"
	}
	return u, "Fixture", owner, epoch, b.needed, viewport
}

func (b *liveFakeBrowser) CachedState() (string, string, string, uint64, bool, v1.BrowserViewport) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.stateLocked()
}

func (b *liveFakeBrowser) signalLocked() {
	for sub := range b.subs {
		select {
		case sub.states <- struct{}{}:
		default:
		}
	}
}

func (b *liveFakeBrowser) SetControlOwner(owner string) error {
	if owner != "agent" && owner != "manual" {
		return errors.New("invalid owner")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	_, _, old, epoch, _, _ := b.stateLocked()
	if owner != old {
		b.owner = owner
		b.epoch = epoch + 1
		b.needed = true
		b.signalLocked()
	}
	return nil
}

func (b *liveFakeBrowser) SubscribeEvents(ctx context.Context) (<-chan v1.BrowserGesture, <-chan struct{}) {
	sub := &liveBrowserSubscription{make(chan v1.BrowserGesture, 64), make(chan struct{}, 1)}
	b.mu.Lock()
	if b.subs == nil {
		b.subs = map[*liveBrowserSubscription]struct{}{}
	}
	b.subs[sub] = struct{}{}
	b.mu.Unlock()
	go func() {
		<-ctx.Done()
		b.mu.Lock()
		delete(b.subs, sub)
		close(sub.gestures)
		close(sub.states)
		b.mu.Unlock()
	}()
	return sub.gestures, sub.states
}

func (b *liveFakeBrowser) Navigate(_ context.Context, u string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.url = u
	b.signalLocked()
	return nil
}

func (b *liveFakeBrowser) Snapshot(context.Context) (v1.BrowserSnapshot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	u, title, owner, epoch, _, viewport := b.stateLocked()
	if owner == "agent" {
		b.needed = false
	}
	b.signalLocked()
	return v1.BrowserSnapshot{URL: u, Title: title, ControlOwner: owner, ControlEpoch: epoch, ObservationNeeded: b.needed, Viewport: viewport, ObservationID: "observation-1", Elements: []v1.BrowserSnapshotElement{}}, nil
}

func (b *liveFakeBrowser) ExecuteAction(_ context.Context, req v1.BrowserAction) (v1.BrowserActionResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	u, title, owner, epoch, needed, viewport := b.stateLocked()
	if owner == "manual" {
		return v1.BrowserActionResult{}, machine.ErrManualControl
	}
	if needed && req.Kind != "navigate" {
		return v1.BrowserActionResult{}, machine.ErrObservationRequired
	}
	for _, phase := range []string{"target", "dispatched", "completed"} {
		for sub := range b.subs {
			select {
			case sub.gestures <- v1.BrowserGesture{ActionID: "action-1", Kind: req.Kind, Phase: phase, Timestamp: time.Now().UTC().Format(time.RFC3339Nano)}:
			default:
			}
		}
	}
	if req.Kind == "navigate" {
		b.url = req.URL
		u = req.URL
	}
	return v1.BrowserActionResult{OK: true, URL: u, Title: title, ControlOwner: owner, ControlEpoch: epoch, ObservationNeeded: needed, Viewport: viewport}, nil
}

func (b *liveFakeBrowser) ResizeViewport(_ context.Context, width, height int) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.viewport = v1.BrowserViewport{Width: width, Height: height}
	b.signalLocked()
	return nil
}

func (b *liveFakeBrowser) ManualPaste(_ context.Context, text string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.pasted = append(b.pasted, text)
	return nil
}

func (b *liveFakeBrowser) ManualHistory(_ context.Context, action string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.history = append(b.history, action)
	return nil
}

func (b *liveFakeBrowser) ManualMouseWithOptions(_ context.Context, action string, x, y float64, button string, dx, dy float64, count int, modifiers []string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.owner != "manual" {
		return errors.New("manual control is not active")
	}
	b.mouseEvents++
	b.lastMouse = browserSocketCommand{Action: action, X: x, Y: y, Button: button, DeltaX: dx, DeltaY: dy, ClickCount: count, Modifiers: modifiers}
	return nil
}

func (b *liveFakeBrowser) ManualKeyWithOptions(_ context.Context, action, key, code, text string, modifiers []string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.owner != "manual" {
		return errors.New("manual control is not active")
	}
	b.keyEvents++
	b.lastKey = browserSocketCommand{Action: action, Key: key, Code: code, Text: text, Modifiers: modifiers}
	return nil
}

func readBrowserMessageType(t *testing.T, conn *memoryPreviewConn, kind string) map[string]any {
	t.Helper()
	for range 20 {
		message := readBrowserSocketMessage(t, conn)
		if message["type"] == kind {
			return message
		}
		if message["type"] == "error" {
			t.Fatalf("unexpected browser error: %v", message)
		}
	}
	t.Fatalf("missing message type %s", kind)
	return nil
}

func TestBrowserMultiViewerStateGesturesAndRichCommands(t *testing.T) {
	s := newLocalTestServer(t)
	fake := &liveFakeBrowser{}
	c := testBrowserSession(s, "shared-browser", fake)
	t.Cleanup(c.cancel)
	viewers := []*memoryPreviewConn{newMemoryPreviewConn(t), newMemoryPreviewConn(t)}
	done := make(chan error, 2)
	for _, conn := range viewers {
		go func() {
			done <- s.HandleTunnelWS(conn.ctx, "/v1/machines/local/browsers/shared-browser/screencast", nil, conn)
		}()
		<-conn.ready
		state := readBrowserMessageType(t, conn, "state")
		if state["controlEpoch"] != float64(1) || state["observationNeeded"] != false || state["viewport"] == nil {
			t.Fatalf("state=%v", state)
		}
		frame := readBrowserMessageType(t, conn, "frame")
		if frame["controlEpoch"] != float64(1) {
			t.Fatalf("frame=%v", frame)
		}
	}
	viewers[0].sendJSON(t, map[string]any{"type": "ack"})
	viewers[0].sendJSON(t, map[string]any{"type": "ping"})
	if msg := readBrowserSocketMessage(t, viewers[0]); msg["type"] != "pong" {
		t.Fatalf("ack/ping=%v", msg)
	}
	viewers[0].sendJSON(t, map[string]any{"type": "paste", "text": "denied before takeover"})
	msg := readBrowserSocketMessage(t, viewers[0])
	errorBody, ok := msg["error"].(map[string]any)
	if msg["type"] != "error" || !ok || errorBody["fatal"] != false {
		t.Fatalf("nonfatal rejection=%v", msg)
	}
	viewers[0].sendJSON(t, map[string]any{"type": "control", "owner": "manual"})
	for _, conn := range viewers {
		state := readBrowserMessageType(t, conn, "state")
		if state["controlOwner"] != "manual" || state["controlEpoch"] != float64(2) || state["observationNeeded"] != true {
			t.Fatalf("broadcast=%v", state)
		}
	}
	for _, command := range []map[string]any{
		{"type": "paste", "text": "你好 pasted"},
		{"type": "history", "action": "back"},
		{"type": "key", "action": "char", "key": "a", "code": "KeyA", "text": "a", "modifiers": []string{"shift"}},
		{"type": "mouse", "action": "click", "x": 10, "y": 20, "clickCount": 2, "modifiers": []string{"ctrl"}},
		{"type": "resize", "width": 1600, "height": 900},
	} {
		viewers[0].sendJSON(t, command)
		readBrowserMessageType(t, viewers[0], "state")
	}
	fake.mu.Lock()
	if len(fake.pasted) != 1 || fake.pasted[0] != "你好 pasted" || len(fake.history) != 1 || fake.lastKey.Code != "KeyA" || fake.lastMouse.ClickCount != 2 || len(fake.lastMouse.Modifiers) != 1 {
		t.Errorf("rich command dispatch: paste=%v history=%v key=%+v mouse=%+v", fake.pasted, fake.history, fake.lastKey, fake.lastMouse)
	}
	fake.mu.Unlock()
	if err := fake.SetControlOwner("agent"); err != nil {
		t.Fatal(err)
	}
	if _, err := fake.Snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	response := authenticatedPreviewRequest(s, "POST", "/v1/machines/local/browsers/shared-browser/actions", strings.NewReader(`{"kind":"fill","selector":"#name","text":"do-not-broadcast-this"}`))
	if response.Code != http.StatusOK {
		t.Fatalf("action=%d %s", response.Code, response.Body)
	}
	for _, conn := range viewers {
		for _, phase := range []string{"target", "dispatched", "completed"} {
			message := readBrowserMessageType(t, conn, "gesture")
			gesture, ok := message["gesture"].(map[string]any)
			if !ok {
				t.Fatalf("invalid gesture message: %v", message)
			}
			if gesture["phase"] != phase || strings.Contains(fmt.Sprint(gesture["label"]), "do-not") {
				t.Fatalf("gesture=%v", message)
			}
		}
	}
	for _, conn := range viewers {
		closeServerTestResource(t, conn)
	}
	for range viewers {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("viewer did not close")
		}
	}
}

func TestBrowserHTTPWireContractsAndObservationRequired(t *testing.T) {
	for _, body := range []string{"", "   ", `{}`, `{"url":"http://localhost:8123/page","width":1600,"height":900}`} {
		t.Run(body, func(t *testing.T) {
			s := newLocalTestServer(t)
			fake := &liveFakeBrowser{}
			s.browserExecutable = "fixture.exe"
			s.newBrowser = func(context.Context, string) (browserSurface, error) { return fake, nil }
			response := authenticatedPreviewRequest(s, "POST", "/v1/machines/local/browsers", strings.NewReader(body))
			if response.Code != http.StatusCreated {
				t.Fatalf("open=%d %s", response.Code, response.Body)
			}
			var session v1.BrowserSession
			if err := json.Unmarshal(response.Body.Bytes(), &session); err != nil {
				t.Fatal(err)
			}
			var legacy v1.ComputerSession
			if err := json.Unmarshal(response.Body.Bytes(), &legacy); err != nil {
				t.Fatal(err)
			}
			if session.ID == "" || legacy != session.ComputerSession || session.MachineID != "local" || session.Kind != "browser" || session.ExpiresAt == "" || session.ControlOwner != "agent" || session.ControlEpoch != 1 || session.Title != "Fixture" || session.URL == "" || session.Viewport.Width == 0 {
				t.Fatalf("open session=%+v", session)
			}
			if strings.Contains(body, "1600") && (session.URL != "http://localhost:8123/page" || session.Viewport.Width != 1600 || session.Viewport.Height != 900) {
				t.Fatalf("open options=%+v", session)
			}
			list := authenticatedPreviewRequest(s, "GET", "/v1/machines/local/browsers", nil)
			var listing struct {
				Browsers []v1.BrowserSession `json:"browsers"`
			}
			if err := json.Unmarshal(list.Body.Bytes(), &listing); err != nil {
				t.Fatal(err)
			}
			if len(listing.Browsers) != 1 || listing.Browsers[0] != session {
				t.Fatalf("list=%+v", listing)
			}
			base := "/v1/machines/local/browsers/" + session.ID
			for _, owner := range []string{"manual", "agent"} {
				response = authenticatedPreviewRequest(s, "POST", base+"/control", strings.NewReader(`{"owner":"`+owner+`"}`))
				if response.Code != http.StatusOK {
					t.Fatal(response.Body.String())
				}
			}
			var control v1.BrowserControlResult
			if err := json.Unmarshal(response.Body.Bytes(), &control); err != nil {
				t.Fatal(err)
			}
			if control.ID != session.ID || control.ControlEpoch != 3 || !control.ObservationNeeded {
				t.Fatalf("control=%+v", control)
			}
			response = authenticatedPreviewRequest(s, "POST", base+"/actions", strings.NewReader(`{"kind":"click","ref":"e1"}`))
			if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"observation_required"`) {
				t.Fatalf("observation error=%d %s", response.Code, response.Body)
			}
			response = authenticatedPreviewRequest(s, "GET", base+"/snapshot", nil)
			var snapshot v1.BrowserSnapshot
			if err := json.Unmarshal(response.Body.Bytes(), &snapshot); err != nil {
				t.Fatal(err)
			}
			if response.Code != 200 || snapshot.ObservationID == "" || snapshot.ObservationNeeded || snapshot.ControlEpoch != 3 {
				t.Fatalf("snapshot=%d %+v", response.Code, snapshot)
			}
			response = authenticatedPreviewRequest(s, "POST", base+"/actions", strings.NewReader(`{"kind":"click","ref":"e1"}`))
			var result v1.BrowserActionResult
			if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
			if response.Code != 200 || !result.OK || result.ControlEpoch != 3 || result.Viewport.Width == 0 {
				t.Fatalf("action=%d %+v", response.Code, result)
			}
		})
	}
}

func TestBrowserHTTPNavigationPolicyAndInvalidOpen(t *testing.T) {
	s := newLocalTestServer(t)
	fake := &liveFakeBrowser{}
	s.browserExecutable = "fixture.exe"
	starts := 0
	s.newBrowser = func(context.Context, string) (browserSurface, error) { starts++; return fake, nil }
	for _, body := range []string{`{"url":"http://169.254.169.254/latest"}`, `{"url":"http://10.0.0.1"}`, `{"url":"file:///private"}`, `{"width":1}`, `{"height":2000}`, `{"unknown":true}`, `{} {}`} {
		response := authenticatedPreviewRequest(s, "POST", "/v1/machines/local/browsers", strings.NewReader(body))
		if response.Code < 400 || starts != 0 {
			t.Fatalf("invalid open launched browser: %d %s", response.Code, response.Body)
		}
	}
	c := testBrowserSession(s, "policy-browser", fake)
	t.Cleanup(c.cancel)
	for _, raw := range []string{"http://192.168.1.1", "http://100.64.0.1", "http://[fc00::1]"} {
		response := authenticatedPreviewRequest(s, "POST", "/v1/machines/local/browsers/policy-browser/actions", strings.NewReader(`{"kind":"navigate","url":"`+raw+`"}`))
		if response.Code != http.StatusForbidden {
			t.Fatalf("navigation=%d %s", response.Code, response.Body)
		}
	}
	response := authenticatedPreviewRequest(s, "POST", "/v1/machines/local/browsers/policy-browser/actions", strings.NewReader(`{"kind":"navigate","url":"http://127.0.0.1:8080"}`))
	if response.Code != 200 {
		t.Fatalf("loopback=%d %s", response.Code, response.Body)
	}
}

func TestTunnelBrowserScreencastAndManualTakeover(t *testing.T) {
	s := newLocalTestServer(t)
	fake := &liveFakeBrowser{}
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
	fake := &liveFakeBrowser{url: "https://allowed.example/page"}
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

func TestBrowserPageScreenshotAndCloseHTTP(t *testing.T) {
	s := newLocalTestServer(t)
	fake := &liveFakeBrowser{url: "https://allowed.example/page", pageText: "visible text"}
	c := testBrowserSession(s, "browser-http", fake)
	page := authenticatedPreviewRequest(s, http.MethodGet, "/v1/machines/local/browsers/browser-http/page", nil)
	var got machine.BrowserPage
	if err := json.Unmarshal(page.Body.Bytes(), &got); err != nil || page.Code != http.StatusOK || got.URL != fake.url || got.Title != "Fixture" || got.Text != fake.pageText {
		t.Fatalf("browser page = %+v, status=%d, err=%v", got, page.Code, err)
	}
	screenshot := authenticatedPreviewRequest(s, http.MethodGet, "/v1/machines/local/browsers/browser-http/screenshot", nil)
	if screenshot.Code != http.StatusOK || screenshot.Header().Get("Content-Type") != "image/png" || screenshot.Body.String() != "png" {
		t.Fatalf("browser screenshot = %d %q %q", screenshot.Code, screenshot.Header().Get("Content-Type"), screenshot.Body.String())
	}
	closed := authenticatedPreviewRequest(s, http.MethodDelete, "/v1/machines/local/browsers/browser-http", nil)
	if closed.Code != http.StatusNoContent || s.computerByID(c.info.ID) != nil {
		t.Fatalf("browser close = %d, session lookup=%p", closed.Code, s.computerByID(c.info.ID))
	}
}

func TestBrowserPageRejectsOversizedText(t *testing.T) {
	s := newLocalTestServer(t)
	fake := &liveFakeBrowser{pageText: strings.Repeat("x", 1<<20+1)}
	testBrowserSession(s, "browser-http", fake)
	page := authenticatedPreviewRequest(s, http.MethodGet, "/v1/machines/local/browsers/browser-http/page", nil)
	if page.Code != http.StatusUnprocessableEntity || strings.Contains(page.Body.String(), fake.pageText) {
		t.Fatalf("oversized browser page = %d %q", page.Code, page.Body.String())
	}
}

func TestDirectBrowserScreencastWebSocket(t *testing.T) {
	s := newLocalTestServer(t)
	fake := &liveFakeBrowser{}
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
