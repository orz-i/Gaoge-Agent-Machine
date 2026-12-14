package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gorilla/websocket"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

type desktopTestSubscription struct {
	gestures chan v1.DesktopGesture
	states   chan struct{}
}

type mockDesktopController struct {
	mu               sync.Mutex
	state            v1.DesktopSnapshot
	subs             map[*desktopTestSubscription]struct{}
	inputs           []v1.DesktopAction
	releases, closed int
	failure          error
	frames           chan []byte
}

func newMockDesktop() *mockDesktopController {
	return &mockDesktopController{state: v1.DesktopSnapshot{ControlOwner: "agent", ControlEpoch: 1, DisplayID: "display-1", Displays: []v1.DesktopDisplay{{ID: "display-1", Primary: true, Width: 2560, Height: 1440}, {ID: "display-2", X: -2560, Width: 2560, Height: 1440}}, Width: 1280, Height: 720, Windows: []v1.DesktopWindow{}}, frames: make(chan []byte, 20), subs: make(map[*desktopTestSubscription]struct{})}
}

func (f *mockDesktopController) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed++
	return nil
}
func (f *mockDesktopController) Click(context.Context, int, int) error { return nil }
func (f *mockDesktopController) Type(context.Context, string) error    { return nil }
func (f *mockDesktopController) Key(context.Context, string) error     { return nil }
func (f *mockDesktopController) CachedState() v1.DesktopSnapshot {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state
}
func (f *mockDesktopController) ControlOwner() string { return f.CachedState().ControlOwner }
func (f *mockDesktopController) signalLocked() {
	for sub := range f.subs {
		select {
		case sub.states <- struct{}{}:
		default:
		}
	}
}

func (f *mockDesktopController) SetControlOwner(owner string) error {
	if owner != "agent" && owner != "manual" {
		return errors.New("invalid owner")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.state.ControlOwner != owner {
		f.state.ControlOwner = owner
		f.state.ControlEpoch++
		f.state.ObservationNeeded = true
		f.signalLocked()
	}
	return nil
}

func (f *mockDesktopController) Snapshot(context.Context) (v1.DesktopSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failure != nil {
		return v1.DesktopSnapshot{}, f.failure
	}
	if f.state.ControlOwner == "agent" {
		f.state.ObservationNeeded = false
	}
	f.state.ObservationID = "observation-1"
	f.signalLocked()
	return f.state, nil
}

func (f *mockDesktopController) Screenshot(ctx context.Context) ([]byte, error) {
	_, err := f.Snapshot(ctx)
	return []byte("png"), err
}

func (f *mockDesktopController) SnapshotWithQuery(ctx context.Context, query v1.DesktopElementQuery) (v1.DesktopSnapshot, error) {
	if query.WantsElements() {
		return v1.DesktopSnapshot{}, machine.ErrDesktopAccessibilityUnavailable
	}
	return f.Snapshot(ctx)
}

func (f *mockDesktopController) ScreenshotWithOptions(ctx context.Context, opts v1.DesktopScreenshotOptions) (v1.DesktopScreenshotResult, error) {
	data, err := f.Screenshot(ctx)
	id := opts.DisplayID
	if id == "" {
		id = f.CachedState().DisplayID
	}
	return v1.DesktopScreenshotResult{PNG: data, Width: 1280, Height: 720, DisplayID: id}, err
}

func (f *mockDesktopController) ExecuteAction(_ context.Context, action v1.DesktopAction) (v1.DesktopActionResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.state.ControlOwner == "manual" {
		return v1.DesktopActionResult{}, machine.ErrDesktopManualControl
	}
	if f.state.ObservationNeeded {
		return v1.DesktopActionResult{}, machine.ErrDesktopObservationRequired
	}
	if f.failure != nil {
		return v1.DesktopActionResult{}, f.failure
	}
	for _, phase := range []string{"target", "dispatched", "completed"} {
		for sub := range f.subs {
			sub.gestures <- v1.DesktopGesture{ActionID: "action-1", Kind: action.Kind, Phase: phase, Label: action.Kind, Timestamp: time.Now().UTC().Format(time.RFC3339Nano)}
		}
	}
	return v1.DesktopActionResult{OK: true, ControlOwner: f.state.ControlOwner, ControlEpoch: f.state.ControlEpoch, Width: 1280, Height: 720, DisplayID: f.state.DisplayID}, nil
}

func (f *mockDesktopController) ManualInput(_ context.Context, action v1.DesktopAction) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failure != nil {
		return f.failure
	}
	f.inputs = append(f.inputs, action)
	return nil
}

func (f *mockDesktopController) ReleaseTrackedInputs() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.releases++
	return nil
}

func (f *mockDesktopController) SelectDisplay(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.state.ControlOwner != "manual" {
		return errors.New("manual control required")
	}
	f.state.DisplayID = id
	f.state.ObservationNeeded = true
	f.signalLocked()
	return nil
}

func (f *mockDesktopController) SubscribeEvents(ctx context.Context) (<-chan v1.DesktopGesture, <-chan struct{}) {
	sub := &desktopTestSubscription{make(chan v1.DesktopGesture, 64), make(chan struct{}, 1)}
	f.mu.Lock()
	f.subs[sub] = struct{}{}
	f.mu.Unlock()
	go func() {
		<-ctx.Done()
		f.mu.Lock()
		delete(f.subs, sub)
		close(sub.gestures)
		close(sub.states)
		f.mu.Unlock()
	}()
	return sub.gestures, sub.states
}

func (f *mockDesktopController) StartDisplayScreencastWithControl(ctx context.Context, _, _, _ int, _ func(*machine.DesktopScreencastControl), callback func([]byte, int, int, string) error) error {
	if err := callback([]byte("jpeg"), 1280, 720, f.CachedState().DisplayID); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case frame := <-f.frames:
			if err := callback(frame, 1280, 720, f.CachedState().DisplayID); err != nil {
				return err
			}
		}
	}
}

func testDesktopSession(t *testing.T, s *Server, f desktopSurface) *computerSession {
	t.Helper()
	s.allowHostDesktop = true
	s.hostDesktopReady = func() bool { return true }
	ctx, cancel := context.WithCancel(s.ctx)
	c := &computerSession{info: v1.ComputerSession{ID: "desktop-test", MachineID: "local", Kind: "desktop", ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}, ctx: ctx, cancel: cancel, desktop: f, control: v1.DesktopControl{Mode: "agent", Token: "legacy-token"}}
	if err := s.bindLegacyGuest(c); err != nil {
		cancel()
		t.Fatal(err)
	}
	s.computerMu.Lock()
	s.computers[c.info.ID] = c
	s.computerMu.Unlock()
	t.Cleanup(cancel)
	return c
}

type desktopErrorCase struct {
	err    error
	status int
	code   string
}

var desktopAccessErrors = []desktopErrorCase{
	{machine.ErrDesktopLocked, http.StatusConflict, "desktop_locked"},
	{machine.ErrDesktopCapturePermissionRequired, http.StatusForbidden, "screen_recording_permission_required"},
	{machine.ErrDesktopInputPermissionRequired, http.StatusForbidden, "accessibility_permission_required"},
}

var desktopControlErrors = append([]desktopErrorCase{
	{machine.ErrDesktopInputBlocked, http.StatusConflict, "uipi_blocked"},
	{machine.ErrDesktopHotkeyBlocked, http.StatusForbidden, "hotkey_blocked"},
}, desktopAccessErrors...)

func checkDesktopHTTPError(t *testing.T, response *httptest.ResponseRecorder, want desktopErrorCase) {
	t.Helper()
	var detail v1.Error
	if err := json.Unmarshal(response.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if response.Code != want.status || detail.Code != want.code || !strings.Contains(detail.Message, want.err.Error()) {
		t.Fatalf("want %d %s for %v, got %d %s", want.status, want.code, want.err, response.Code, response.Body)
	}
}

func TestDesktopHTTPContractsAndErrors(t *testing.T) {
	s := newLocalTestServer(t)
	f := newMockDesktop()
	testDesktopSession(t, s, f)
	base := "/v1/machines/local/desktops/desktop-test"
	list := authenticatedPreviewRequest(s, "GET", "/v1/machines/local/desktops", nil)
	var listing struct {
		Desktops []v1.DesktopSession `json:"desktops"`
	}
	if err := json.Unmarshal(list.Body.Bytes(), &listing); err != nil {
		t.Fatal(err)
	}
	if list.Code != 200 || len(listing.Desktops) != 1 || listing.Desktops[0].Control.Token != "legacy-token" || listing.Desktops[0].ControlEpoch != 1 {
		t.Fatalf("list: %d %s", list.Code, list.Body)
	}
	for _, owner := range []string{"manual", "agent"} {
		field := "owner"
		if owner == "agent" {
			field = "mode"
		}
		response := authenticatedPreviewRequest(s, "POST", base+"/control", strings.NewReader(`{"`+field+`":"`+owner+`"}`))
		var control v1.DesktopControlResult
		if err := json.Unmarshal(response.Body.Bytes(), &control); err != nil {
			t.Fatal(err)
		}
		if response.Code != 200 || control.ID != "desktop-test" || control.ControlOwner != owner || !control.ObservationNeeded {
			t.Fatalf("control: %d %s", response.Code, response.Body)
		}
		response = authenticatedPreviewRequest(s, "POST", base+"/actions", strings.NewReader(`{"kind":"click"}`))
		code := "manual_control"
		if owner == "agent" {
			code = "observation_required"
		}
		var detail v1.Error
		if err := json.Unmarshal(response.Body.Bytes(), &detail); err != nil {
			t.Fatal(err)
		}
		if response.Code != http.StatusConflict || detail.Code != code || !strings.Contains(detail.Message, "desktop") || strings.Contains(detail.Message, "browser") {
			t.Fatalf("ownership: %d %s", response.Code, response.Body)
		}
	}
	for _, route := range []string{"/snapshot", "/screenshot?displayId=display-2"} {
		response := authenticatedPreviewRequest(s, "GET", base+route, nil)
		if response.Code != 200 || f.CachedState().ObservationNeeded {
			t.Fatalf("observe: %d %s", response.Code, response.Body)
		}
		if strings.Contains(route, "screenshot") && (response.Header().Get("X-Desktop-Width") != "1280" || response.Header().Get("X-Desktop-Height") != "720" || response.Header().Get("X-Desktop-Display-Id") != "display-2") {
			t.Fatal("missing screenshot metadata")
		}
	}
	response := authenticatedPreviewRequest(s, "POST", base+"/actions", strings.NewReader(`{"kind":"type","text":"secret"}`))
	if response.Code != 200 || !strings.Contains(response.Body.String(), `"ok":true`) {
		t.Fatalf("action %d %s", response.Code, response.Body)
	}
	for _, tc := range desktopControlErrors {
		f.mu.Lock()
		f.failure = fmt.Errorf("action: %w", tc.err)
		f.mu.Unlock()
		response = authenticatedPreviewRequest(s, "POST", base+"/actions", strings.NewReader(`{"kind":"click"}`))
		checkDesktopHTTPError(t, response, tc)
	}
	response = authenticatedPreviewRequest(s, "DELETE", base, nil)
	if response.Code != 204 {
		t.Fatalf("close: %d %s", response.Code, response.Body)
	}
	if f.closed != 1 {
		t.Fatal("desktop did not close")
	}
}

func TestDesktopMultiViewerTunnelManualAndGestures(t *testing.T) {
	s := newLocalTestServer(t)
	f := newMockDesktop()
	testDesktopSession(t, s, f)
	viewers := []*memoryPreviewConn{newMemoryPreviewConn(t), newMemoryPreviewConn(t)}
	done := make(chan error, 2)
	for _, conn := range viewers {
		go func() {
			done <- s.HandleTunnelWS(conn.ctx, "/v1/machines/local/desktops/desktop-test/screencast", nil, conn)
		}()
		select {
		case <-conn.ready:
		case <-time.After(3 * time.Second):
			t.Fatal("desktop tunnel not ready")
		}
		state := readBrowserMessageType(t, conn, "state")
		if state["controlOwner"] != "agent" || state["controlEpoch"] != float64(1) {
			t.Fatalf("state: %v", state)
		}
		frame := readBrowserMessageType(t, conn, "frame")
		if frame["format"] != "jpeg" || frame["displayId"] != "display-1" || frame["data"] != "anBlZw==" {
			t.Fatalf("frame: %v", frame)
		}
	}
	viewers[0].sendJSON(t, desktopSocketCommand{Type: "control", Owner: "manual"})
	for _, conn := range viewers {
		for readBrowserMessageType(t, conn, "state")["controlOwner"] != "manual" {
		}
	}
	for _, command := range []desktopSocketCommand{
		{Type: "mouse", Action: "down", X: 10, Y: 20, Button: "left"},
		{Type: "key", Action: "down", Key: "Control"},
		{Type: "paste", Text: "你好😀"},
		{Type: "hotkey", Keys: []string{"Ctrl", "C"}},
		{Type: "display", DisplayID: "display-2"},
	} {
		viewers[0].sendJSON(t, command)
		state := readBrowserMessageType(t, viewers[0], "state")
		if command.Type == "display" {
			for state["displayId"] != command.DisplayID {
				state = readBrowserMessageType(t, viewers[0], "state")
			}
		}
	}
	f.mu.Lock()
	if len(f.inputs) != 4 || f.inputs[0].Button != "left" || f.inputs[1].Key != "Control" || f.inputs[2].Text != "你好😀" || len(f.inputs[3].Keys) != 2 {
		t.Errorf("manual dispatch: %+v", f.inputs)
	}
	f.mu.Unlock()
	if f.CachedState().DisplayID != "display-2" {
		t.Fatal("display was not switched")
	}
	if err := f.SetControlOwner("agent"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Snapshot(context.Background()); err != nil {
		t.Fatal(err)
	}
	response := authenticatedPreviewRequest(s, "POST", "/v1/machines/local/desktops/desktop-test/actions", strings.NewReader(`{"kind":"type","text":"do-not-broadcast"}`))
	if response.Code != 200 {
		t.Fatalf("AI action: %d %s", response.Code, response.Body)
	}
	for _, conn := range viewers {
		for _, phase := range []string{"target", "dispatched", "completed"} {
			message := readBrowserMessageType(t, conn, "gesture")
			gesture, ok := message["gesture"].(map[string]any)
			if !ok || gesture["phase"] != phase || gesture["label"] != "type" {
				t.Fatalf("gesture: %v", message)
			}
		}
	}
	if err := f.SetControlOwner("manual"); err != nil {
		t.Fatal(err)
	}
	for _, conn := range viewers {
		closeServerTestResource(t, conn)
	}
	for range 2 {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("viewer leaked")
		}
	}
	if f.ControlOwner() != "manual" {
		t.Fatal("disconnect handed back agent control")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.releases != 1 {
		t.Fatalf("disconnect releases: %d", f.releases)
	}
}

func TestDesktopSocketAckPauseResume(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		host := newMockDesktop()
		conn := newMemoryPreviewConn(t)
		defer conn.cancel()
		ws := &computerWS{ctx: conn.ctx, cancel: conn.cancel, conn: conn, kind: "desktop"}
		go serveDesktopScreencast(ws, &computerSession{desktop: host}, host)
		readBrowserMessageType(t, conn, "state")
		readBrowserMessageType(t, conn, "frame")
		conn.sendJSON(t, desktopSocketCommand{Type: "pause"})
		conn.sendJSON(t, desktopSocketCommand{Type: "ack"})
		synctest.Wait()
		host.frames <- []byte("next")
		synctest.Wait()
		if len(conn.output) != 0 {
			t.Fatal("sent frame while paused")
		}
		conn.sendJSON(t, desktopSocketCommand{Type: "resume"})
		if frame := readBrowserMessageType(t, conn, "frame"); frame["data"] != "bmV4dA==" {
			t.Fatalf("resume: %v", frame)
		}
		host.frames <- []byte("third")
		synctest.Wait()
		if len(conn.output) != 0 {
			t.Fatal("sent frame before acknowledgement")
		}
		conn.sendJSON(t, desktopSocketCommand{Type: "ack"})
		if frame := readBrowserMessageType(t, conn, "frame"); frame["data"] != "dGhpcmQ=" {
			t.Fatalf("ack: %v", frame)
		}
	})
}

func TestDesktopSocketNonfatalErrors(t *testing.T) {
	s := newLocalTestServer(t)
	f := newMockDesktop()
	testDesktopSession(t, s, f)
	conn := newMemoryPreviewConn(t)
	done := make(chan error, 1)
	go func() {
		done <- s.HandleTunnelWS(conn.ctx, "/v1/machines/local/desktops/desktop-test/screencast", nil, conn)
	}()
	readBrowserMessageType(t, conn, "state")
	readBrowserMessageType(t, conn, "frame")
	conn.sendJSON(t, desktopSocketCommand{Type: "control", Owner: "manual"})
	readBrowserMessageType(t, conn, "state")
	for _, tc := range desktopControlErrors {
		f.mu.Lock()
		f.failure = fmt.Errorf("private input: %w", tc.err)
		f.mu.Unlock()
		conn.sendJSON(t, desktopSocketCommand{Type: "paste", Text: "private"})
		message := readBrowserMessageType(t, conn, "error")
		body, ok := message["error"].(map[string]any)
		if !ok || body["code"] != tc.code || body["fatal"] != false || body["message"] != "desktop control request was rejected" {
			t.Fatalf("want nonfatal %s for %v, got %v", tc.code, tc.err, message)
		}
	}
	conn.sendJSON(t, desktopSocketCommand{Type: "ping"})
	readBrowserMessageType(t, conn, "pong")
	closeServerTestResource(t, conn)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("socket leaked")
	}
}

func TestDirectDesktopWebSocketAndTunnelPaths(t *testing.T) {
	s := newLocalTestServer(t)
	testDesktopSession(t, s, newMockDesktop())
	httpServer := httptest.NewServer(s)
	defer httpServer.Close()
	endpoint := strings.Replace(httpServer.URL, "http://", "ws://", 1) + "/v1/machines/local/desktops/desktop-test/screencast"
	conn, response, err := websocket.DefaultDialer.Dial(endpoint, http.Header{"Authorization": {"Bearer " + strings.Repeat("t", 32)}})
	if response != nil && response.Body != nil {
		defer closeServerTestResource(t, response.Body)
	}
	if err != nil {
		t.Fatal(err)
	}
	defer closeServerTestResource(t, conn)
	for _, kind := range []string{"state", "frame"} {
		if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		var message map[string]any
		if err := conn.ReadJSON(&message); err != nil {
			t.Fatal(err)
		}
		if message["type"] != kind {
			t.Fatalf("message: %v", message)
		}
	}
	for _, path := range []string{"/v1/machines/local/desktops/x/screencast?token=x", "/v1/machines/local/desktops//screencast", "/v1/machines/invalid/desktops/x/screencast", "/v1/machines/local/desktops/x/screenshot"} {
		if _, _, _, ok := tunnelMachineRoute(path); ok {
			t.Fatalf("accepted invalid route %s", path)
		}
	}
}

type legacyMockDesktop struct{ clicks int }

func (*legacyMockDesktop) Close() error                               { return nil }
func (*legacyMockDesktop) Screenshot(context.Context) ([]byte, error) { return []byte("png"), nil }
func (f *legacyMockDesktop) Click(context.Context, int, int) error    { f.clicks++; return nil }
func (*legacyMockDesktop) Type(context.Context, string) error         { return nil }
func (*legacyMockDesktop) Key(context.Context, string) error          { return nil }

func TestDesktopLegacyLeaseAndNoContentRemainCompatible(t *testing.T) {
	s := newLocalTestServer(t)
	f := &legacyMockDesktop{}
	testDesktopSession(t, s, f)
	base := "/v1/machines/local/desktops/desktop-test"
	for _, token := range []string{"", "wrong", "legacy-token"} {
		response := authenticatedPreviewRequest(s, "POST", base+"/actions", strings.NewReader(`{"kind":"click","control_token":"`+token+`"}`))
		want := 403
		if token == "legacy-token" {
			want = 204
		}
		if response.Code != want {
			t.Fatalf("legacy action: %d %s", response.Code, response.Body)
		}
	}
	response := authenticatedPreviewRequest(s, "POST", base+"/control", strings.NewReader(`{"mode":"manual"}`))
	var lease v1.DesktopControl
	if err := json.Unmarshal(response.Body.Bytes(), &lease); err != nil {
		t.Fatal(err)
	}
	if response.Code != 200 || lease.Mode != "manual" || lease.Token == "" || lease.Token == "legacy-token" {
		t.Fatalf("legacy lease: %d %s", response.Code, response.Body)
	}
	var fields map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 2 {
		t.Fatalf("legacy response changed: %v", fields)
	}
	response = authenticatedPreviewRequest(s, "POST", base+"/actions", strings.NewReader(`{"kind":"click","control_token":"legacy-token"}`))
	if response.Code != 403 {
		t.Fatal("previous lease remained valid")
	}
	response = authenticatedPreviewRequest(s, "POST", base+"/actions", strings.NewReader(`{"kind":"click","control_token":"`+lease.Token+`"}`))
	if response.Code != 204 || f.clicks != 2 {
		t.Fatalf("legacy manual action: %d %s", response.Code, response.Body)
	}
}

func TestDesktopHostOptInAndStartup(t *testing.T) {
	s := newLocalTestServer(t)
	s.hostDesktopReady = func() bool {
		t.Fatal("checked the host desktop without opt-in")
		return false
	}
	checkAdvertised := func(want bool) {
		t.Helper()
		response := authenticatedPreviewRequest(s, "GET", "/v1/machines", nil)
		var machines []v1.Machine
		if err := json.Unmarshal(response.Body.Bytes(), &machines); err != nil {
			t.Fatal(err)
		}
		if response.Code != http.StatusOK || len(machines) != 1 || machines[0].Desktop != want {
			t.Fatalf("want desktop=%v, got %d %s", want, response.Code, response.Body)
		}
	}
	const path = "/v1/machines/local/desktops"
	host := newMockDesktop()
	var starts []machine.HostDesktopOptions
	s.newHostDesktop = func(_ context.Context, opts machine.HostDesktopOptions) (hostDesktopSurface, error) {
		starts = append(starts, opts)
		return host, nil
	}
	checkAdvertised(false)
	response := authenticatedPreviewRequest(s, "POST", path, strings.NewReader(`{}`))
	checkDesktopHTTPError(t, response, desktopErrorCase{errDisabled, http.StatusConflict, "disabled"})
	if len(starts) != 0 {
		t.Fatal("started a host desktop without opt-in")
	}

	s.allowHostDesktop = true
	s.hostDesktopReady = func() bool { return false }
	checkAdvertised(false)
	s.hostDesktopReady = func() bool { return true }
	checkAdvertised(true)
	response = authenticatedPreviewRequest(s, "POST", path, strings.NewReader(`{"displayId":"display-1","width":1280,"height":800}`))
	want := machine.HostDesktopOptions{DisplayID: "display-1", Width: 1280, Height: 800}
	if len(starts) != 1 || starts[0] != want {
		t.Fatalf("host desktop starts: %+v", starts)
	}
	var session v1.DesktopSession
	if err := json.Unmarshal(response.Body.Bytes(), &session); err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusCreated || session.ControlOwner != "agent" || session.ControlEpoch != 1 || session.Control.Token == "" || session.Width != 1280 || len(session.Displays) != 2 {
		t.Fatalf("host open: %d %s", response.Code, response.Body)
	}
	response = authenticatedPreviewRequest(s, "DELETE", path+"/"+session.ID, nil)
	if response.Code != http.StatusNoContent || host.closed != 1 {
		t.Fatalf("host close: %d %s, closes=%d", response.Code, response.Body, host.closed)
	}
}

func TestDesktopUnavailableAdmission(t *testing.T) {
	for _, tc := range []struct {
		os               string
		optIn, available bool
		want             error
	}{
		{"darwin", false, true, errDisabled},
		{"darwin", true, false, machine.ErrDesktopLocked},
		{"windows", true, false, errDisabled},
		{"windows", true, true, machine.ErrDesktopLocked},
		{"linux", true, false, errDisabled},
	} {
		s := &Server{allowHostDesktop: tc.optIn}
		s.newHostDesktop = func(context.Context, machine.HostDesktopOptions) (hostDesktopSurface, error) {
			return nil, machine.ErrDesktopLocked
		}
		m := v1.Machine{Backend: "local", OS: tc.os, Desktop: tc.available}
		err := s.startDesktop(&computerSession{ctx: t.Context()}, m, v1.DesktopCreate{})
		if !errors.Is(err, tc.want) {
			t.Fatalf("%s opt-in=%v available=%v: got %v, want %v", tc.os, tc.optIn, tc.available, err, tc.want)
		}
	}
}

type desktopAdmissionBackend struct {
	machine.ContainerBackend
	info machine.ContainerInfo
}

func (b *desktopAdmissionBackend) Inspect(context.Context, string) (machine.ContainerInfo, error) {
	return b.info, nil
}

func (*desktopAdmissionBackend) StartDesktop(context.Context, string, machine.DesktopOptions) (*machine.Desktop, error) {
	// An admitted request reaches the guest backend, which owns startup errors.
	return nil, machine.ErrConflict
}

func (*desktopAdmissionBackend) Close() error { return nil }

func TestContainerDesktopAdmission(t *testing.T) {
	s := newLocalTestServer(t)
	guest := &desktopAdmissionBackend{}
	s.docker = guest
	s.hostDesktopReady = func() bool {
		t.Fatal("checked the host desktop for a container")
		return false
	}
	s.newHostDesktop = func(context.Context, machine.HostDesktopOptions) (hostDesktopSurface, error) {
		t.Fatal("opened a host desktop for a container")
		return nil, nil
	}
	guest.info.ID = strings.Repeat("a", 64)
	path := "/v1/machines/" + guest.info.ID + "/desktops"
	for _, backend := range []string{"container", "docker", "wslc"} {
		guest.info.Backend = backend
		s.allowHostDesktop, guest.info.Desktop = true, false
		response := authenticatedPreviewRequest(s, "POST", path, nil)
		checkDesktopHTTPError(t, response, desktopErrorCase{errDisabled, http.StatusConflict, "disabled"})
		s.allowHostDesktop, guest.info.Desktop = false, true
		response = authenticatedPreviewRequest(s, "POST", path, nil)
		checkDesktopHTTPError(t, response, desktopErrorCase{machine.ErrConflict, http.StatusConflict, "conflict"})
	}
}

func TestDesktopMacOSStartupErrors(t *testing.T) {
	s := newLocalTestServer(t)
	s.allowHostDesktop = true
	// macOS must reach the driver even when the preview capability is false.
	s.hostDesktopReady = func() bool { return runtime.GOOS != "darwin" }
	unsupported := desktopErrorCase{machine.ErrHostDesktopUnsupported, http.StatusForbidden, "disabled"}
	for _, tc := range append([]desktopErrorCase{unsupported}, desktopAccessErrors...) {
		s.newHostDesktop = func(context.Context, machine.HostDesktopOptions) (hostDesktopSurface, error) {
			return nil, fmt.Errorf("startup: %w", tc.err)
		}
		response := authenticatedPreviewRequest(s, "POST", "/v1/machines/local/desktops", strings.NewReader(`{}`))
		checkDesktopHTTPError(t, response, tc)
	}
	if sessions := s.computerSessions("local", "desktop"); len(sessions) != 0 {
		t.Fatal("failed host startup left a live desktop session")
	}
}

type viewportTestDesktop struct {
	*mockDesktopController
	viewportCh chan [3]int
}

func (f *viewportTestDesktop) StartDisplayScreencastWithControl(
	ctx context.Context,
	quality, maxWidth, maxHeight int,
	onControl func(*machine.DesktopScreencastControl),
	callback func([]byte, int, int, string) error,
) error {
	if onControl != nil {
		onControl(&machine.DesktopScreencastControl{Update: func(q, w, h int) {
			f.viewportCh <- [3]int{q, w, h}
		}})
	}
	return f.mockDesktopController.StartDisplayScreencastWithControl(ctx, quality, maxWidth, maxHeight, nil, callback)
}

func TestDesktopSocketViewportAndNormalizedMouse(t *testing.T) {
	s := newLocalTestServer(t)
	f := &viewportTestDesktop{mockDesktopController: newMockDesktop(), viewportCh: make(chan [3]int, 8)}
	testDesktopSession(t, s, f)
	conn := newMemoryPreviewConn(t)
	done := make(chan error, 1)
	go func() {
		done <- s.HandleTunnelWS(conn.ctx, "/v1/machines/local/desktops/desktop-test/screencast", nil, conn)
	}()
	state := readBrowserMessageType(t, conn, "state")
	if state["controlOwner"] != "agent" {
		t.Fatalf("expected agent control: %v", state)
	}
	readBrowserMessageType(t, conn, "frame")

	// 1. Viewport update succeeds while controlOwner == "agent" (viewing quality is not a control mutation).
	conn.sendJSON(t, desktopSocketCommand{Type: "viewport", MaxWidth: 1920, MaxHeight: 1080, Quality: 80})
	select {
	case got := <-f.viewportCh:
		if got != [3]int{80, 1920, 1080} {
			t.Fatalf("viewport = %v, want [80 1920 1080]", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("viewport command was not delivered to screencast control")
	}
	if f.ControlOwner() != "agent" || f.CachedState().ObservationNeeded {
		t.Fatalf("viewport altered control/observation state: %+v", f.CachedState())
	}

	// 2. Invalid viewport bounds return non-fatal input_rejected errors.
	for _, invalid := range []desktopSocketCommand{
		{Type: "viewport", MaxWidth: 100},
		{Type: "viewport", MaxWidth: 5000},
		{Type: "viewport", MaxHeight: 100},
		{Type: "viewport", MaxHeight: 3000},
		{Type: "viewport", Quality: 10},
		{Type: "viewport", Quality: 99},
	} {
		conn.sendJSON(t, invalid)
		msg := readBrowserMessageType(t, conn, "error")
		body, ok := msg["error"].(map[string]any)
		if !ok || body["code"] != "input_rejected" || body["fatal"] != false {
			t.Fatalf("invalid viewport %+v response: %v", invalid, msg)
		}
	}

	// 3. Switch to manual and verify normalized mouse preserves exact float precision while frame rounds.
	conn.sendJSON(t, desktopSocketCommand{Type: "control", Owner: "manual"})
	readBrowserMessageType(t, conn, "state")

	conn.sendJSON(t, desktopSocketCommand{Type: "mouse", Action: "click", CoordSpace: "normalized", X: 0.3333333, Y: 0.6666667, Button: "left"})
	readBrowserMessageType(t, conn, "state")
	conn.sendJSON(t, desktopSocketCommand{Type: "mouse", Action: "click", CoordSpace: "frame", X: 100.6, Y: 200.4, Button: "left"})
	readBrowserMessageType(t, conn, "state")

	// Reject out-of-range normalized mouse coordinates and unsupported coordSpace.
	for _, invalid := range []desktopSocketCommand{
		{Type: "mouse", Action: "click", CoordSpace: "normalized", X: -0.1, Y: 0.5},
		{Type: "mouse", Action: "click", CoordSpace: "normalized", X: 0.5, Y: 1.1},
		{Type: "mouse", Action: "click", CoordSpace: "screen", X: 100, Y: 100},
	} {
		conn.sendJSON(t, invalid)
		msg := readBrowserMessageType(t, conn, "error")
		body, ok := msg["error"].(map[string]any)
		if !ok || body["code"] != "input_rejected" || body["fatal"] != false {
			t.Fatalf("invalid mouse %+v response: %v", invalid, msg)
		}
	}

	f.mu.Lock()
	inputs := append([]v1.DesktopAction{}, f.inputs...)
	f.mu.Unlock()
	if len(inputs) != 2 {
		t.Fatalf("manual inputs count = %d, want 2: %+v", len(inputs), inputs)
	}
	if inputs[0].CoordSpace != "normalized" || inputs[0].X != 0.3333333 || inputs[0].Y != 0.6666667 {
		t.Fatalf("normalized mouse did not preserve precision: %+v", inputs[0])
	}
	if inputs[1].CoordSpace != "frame" || inputs[1].X != 101 || inputs[1].Y != 200 {
		t.Fatalf("frame mouse did not round: %+v", inputs[1])
	}

	closeServerTestResource(t, conn)
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("socket leaked")
	}
}
