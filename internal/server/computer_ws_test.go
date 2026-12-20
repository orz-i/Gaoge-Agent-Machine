package server

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestComputerSocketInvalidMessagesCloseAfterError(t *testing.T) {
	s := newLocalTestServer(t)
	t.Cleanup(testBrowserSession(s, "browser-test", &liveFakeBrowser{}).cancel)
	for _, tc := range []struct {
		name       string
		frame      int
		data       string
		code, text string
	}{
		{"binary", websocket.BinaryMessage, "{}", "invalid_frame", "browser control requires JSON text messages"},
		{"malformed", websocket.TextMessage, "{", "invalid_json", "browser control message is invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := newMemoryPreviewConn(t)
			path := "/v1/machines/local/browsers/browser-test/screencast"
			done := make(chan error, 1)
			go func() { done <- s.HandleTunnelWS(conn.ctx, path, nil, conn) }()
			readBrowserMessageType(t, conn, "frame")
			conn.send(t, tc.frame, []byte(tc.data))
			message := readBrowserMessageType(t, conn, "error")
			body, ok := message["error"].(map[string]any)
			if !ok || body["code"] != tc.code || body["message"] != tc.text || body["fatal"] != true {
				t.Fatalf("unexpected error: %v", message)
			}
			select {
			case err := <-done:
				if err != nil || conn.ctx.Err() == nil {
					t.Fatalf("close: %v, transport: %v", err, conn.ctx.Err())
				}
			case <-time.After(3 * time.Second):
				t.Fatal("socket did not terminate after fatal message")
			}
		})
	}
}

type computerTestControl struct {
	owner    string
	setErr   error
	gestures chan string
	states   chan struct{}
}

func (s *computerTestControl) ControlOwner() string { return s.owner }

func (s *computerTestControl) SetControlOwner(owner string) error {
	if s.setErr != nil {
		return s.setErr
	}
	s.owner = owner
	return nil
}

func (s *computerTestControl) SubscribeEvents(context.Context) (<-chan string, <-chan struct{}) {
	return s.gestures, s.states
}

type failedComputerSocketConn struct{ err error }

func (*failedComputerSocketConn) ReadMessage() (int, []byte, error) {
	return 0, nil, errors.New("closed")
}
func (c *failedComputerSocketConn) WriteMessage(int, []byte) error { return c.err }
func (*failedComputerSocketConn) Close() error                     { return nil }

func TestComputerWSAccessAndSendFailures(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	denied := &computerWS{ctx: ctx, cancel: cancel, conn: newMemoryPreviewConn(t), allowed: func() bool { return false }}
	if err := denied.checkAccess(); !errors.Is(err, errDenied) || ctx.Err() == nil {
		t.Fatalf("revoked socket access = %v, context = %v", err, ctx.Err())
	}
	expired, stopExpired := context.WithCancel(context.Background())
	stopExpired()
	if err := (&computerWS{ctx: expired, cancel: stopExpired, allowed: func() bool { return true }}).checkAccess(); !errors.Is(err, context.Canceled) {
		t.Fatalf("closed socket access = %v", err)
	}

	marshal := &computerWS{ctx: context.Background(), cancel: func() {}, conn: &failedComputerSocketConn{err: errors.New("unused")}}
	if err := marshal.send(make(chan int)); err == nil {
		t.Fatal("unmarshalable socket state was accepted")
	}

	writeCtx, stopWrite := context.WithCancel(context.Background())
	defer stopWrite()
	writeErr := errors.New("socket write failed")
	failed := &computerWS{ctx: writeCtx, cancel: stopWrite, conn: &failedComputerSocketConn{err: writeErr}}
	if err := failed.send(map[string]string{"type": "state"}); !errors.Is(err, writeErr) || writeCtx.Err() == nil {
		t.Fatalf("socket write failure = %v, context = %v", err, writeCtx.Err())
	}

	deniedCtx, stopDenied := context.WithCancel(context.Background())
	defer stopDenied()
	deniedSend := &computerWS{ctx: deniedCtx, cancel: stopDenied, conn: &failedComputerSocketConn{err: errors.New("unexpected write")}, allowed: func() bool { return false }}
	if err := deniedSend.send(map[string]string{"type": "state"}); !errors.Is(err, errDenied) {
		t.Fatalf("revoked socket send = %v", err)
	}
}

func TestForwardComputerEventsSendsGestureAndState(t *testing.T) {
	conn := newMemoryPreviewConn(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ws := &computerWS{ctx: ctx, cancel: cancel, conn: conn, state: func() any { return map[string]string{"type": "state"} }}
	gestures := make(chan string, 1)
	states := make(chan struct{}, 1)
	done := make(chan struct{})
	go func() {
		forwardComputerEvents(ws, gestures, states)
		close(done)
	}()
	gestures <- "click"
	message := readBrowserMessageType(t, conn, "gesture")
	if message["gesture"] != "click" {
		t.Fatalf("gesture event: %v", message)
	}
	states <- struct{}{}
	if message = readBrowserMessageType(t, conn, "state"); message["type"] != "state" {
		t.Fatalf("state event: %v", message)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("computer event forwarder did not stop after cancellation")
	}
}

func TestForwardComputerEventsCancelsAfterWriteFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gestures := make(chan string, 1)
	gestures <- "click"
	ws := &computerWS{ctx: ctx, cancel: cancel, conn: &failedComputerSocketConn{err: errors.New("gesture write failed")}}
	forwardComputerEvents(ws, gestures, make(chan struct{}))
	if ctx.Err() == nil {
		t.Fatal("failed gesture write did not cancel the socket")
	}
}

func TestForwardComputerEventsStopsWhenEventChannelCloses(t *testing.T) {
	for _, test := range []struct {
		name string
		make func() (<-chan string, <-chan struct{})
	}{
		{
			name: "gesture channel",
			make: func() (<-chan string, <-chan struct{}) {
				gestures := make(chan string)
				states := make(chan struct{})
				close(gestures)
				return gestures, states
			},
		},
		{
			name: "state channel",
			make: func() (<-chan string, <-chan struct{}) {
				gestures := make(chan string)
				states := make(chan struct{})
				close(states)
				return gestures, states
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			gestures, states := test.make()
			ws := &computerWS{ctx: ctx, cancel: cancel, conn: newMemoryPreviewConn(t)}
			done := make(chan struct{})
			go func() {
				forwardComputerEvents(ws, gestures, states)
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				t.Fatal("computer event forwarder did not stop after channel close")
			}
		})
	}
}

func TestReadComputerCommandsStopsOnCanceledDispatch(t *testing.T) {
	conn := newMemoryPreviewConn(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ws := &computerWS{ctx: ctx, cancel: cancel, conn: conn, allowed: func() bool { return true }}
	done := make(chan struct{})
	go func() {
		readComputerCommands[string](ws, func(string) error { return context.Canceled })
		close(done)
	}()
	conn.send(t, websocket.TextMessage, []byte(`"stop"`))
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("canceled command dispatch did not stop the reader")
	}
}

func TestRunComputerWSReturnsWhenInitialStateWriteFails(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	writeErr := errors.New("initial state write failed")
	ws := &computerWS{ctx: ctx, cancel: cancel, conn: &failedComputerSocketConn{err: writeErr}, state: func() any { return "state" }}
	control := &computerTestControl{owner: "agent", gestures: make(chan string), states: make(chan struct{})}
	runComputerWS[string, string](ws, control, func() error { return nil }, func(string) error { return nil })
	if ctx.Err() == nil {
		t.Fatal("initial state write failure did not cancel the socket")
	}
}

func TestComputerWSReportsAndTransfersControl(t *testing.T) {
	conn := newMemoryPreviewConn(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ws := &computerWS{ctx: ctx, cancel: cancel, conn: conn, state: func() any { return map[string]string{"type": "state"} }}
	ws.report(errors.New("rejected"), "input_rejected", "control request was rejected")
	message := readBrowserMessageType(t, conn, "error")
	body, ok := message["error"].(map[string]any)
	if !ok || body["fatal"] != false || body["code"] != "input_rejected" {
		t.Fatalf("nonfatal socket error: %v", message)
	}

	ws.report(nil, "invalid_json", "control message is invalid")
	message = readBrowserMessageType(t, conn, "error")
	body, ok = message["error"].(map[string]any)
	if !ok || body["fatal"] != true || body["code"] != "invalid_json" {
		t.Fatalf("fatal socket error: %v", message)
	}

	control := &computerTestControl{owner: "agent"}
	if err := transferComputerControl(ws, control, "agent"); err != nil {
		t.Fatal(err)
	}
	if message = readBrowserMessageType(t, conn, "state"); message["type"] != "state" {
		t.Fatalf("same-owner transfer state: %v", message)
	}
	if err := transferComputerControl(ws, control, "manual"); err != nil || control.owner != "manual" {
		t.Fatalf("control transfer owner=%q error=%v", control.owner, err)
	}
	control.setErr = errors.New("owner update failed")
	if err := transferComputerControl(ws, control, "agent"); !errors.Is(err, control.setErr) {
		t.Fatalf("failed control transfer: %v", err)
	}
}

func TestComputerWSReportCancelsAfterWriteFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ws := &computerWS{ctx: ctx, cancel: cancel, conn: &failedComputerSocketConn{err: errors.New("error write failed")}}
	ws.report(nil, "invalid_json", "control message is invalid")
	if ctx.Err() == nil {
		t.Fatal("failed error frame write did not cancel the socket")
	}
}

func TestRunComputerWSReportsStreamFailure(t *testing.T) {
	conn := newMemoryPreviewConn(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopClose := context.AfterFunc(ctx, func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	})
	defer stopClose()
	ws := &computerWS{ctx: ctx, cancel: cancel, conn: conn, state: func() any { return map[string]string{"type": "state"} }}
	control := &computerTestControl{owner: "agent", gestures: make(chan string), states: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		runComputerWS[string, string](ws, control, func() error { return errors.New("stream failed") }, func(string) error { return nil })
		close(done)
	}()
	readBrowserMessageType(t, conn, "state")
	message := readBrowserMessageType(t, conn, "error")
	body, ok := message["error"].(map[string]any)
	if !ok || body["code"] != "screencast_failed" || body["fatal"] != true {
		t.Fatalf("stream failure error: %v", message)
	}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("failed stream did not stop the computer socket")
	}
}

func TestComputerScreencastRejectsUnknownSession(t *testing.T) {
	s := newLocalTestServer(t)
	req := httptest.NewRequest("GET", "/v1/machines/local/browsers/missing/screencast", nil)
	req.SetPathValue("machine", "local")
	req.SetPathValue("session", "missing")
	writer := httptest.NewRecorder()
	s.computerScreencast("browser").ServeHTTP(writer, req)
	if writer.Code != 404 {
		t.Fatalf("unknown computer socket status = %d, body %s", writer.Code, writer.Body)
	}
}
