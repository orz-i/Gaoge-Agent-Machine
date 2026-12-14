package server

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/tunnel"
)

func TestComputerSocketInvalidMessagesCloseAfterError(t *testing.T) {
	s := newLocalTestServer(t)
	t.Cleanup(testBrowserSession(s, "browser-test", &liveFakeBrowser{}).cancel)
	host := newMockDesktop()
	testDesktopSession(t, s, host)
	for _, tc := range []struct {
		name, kind string
		frame      int
		data       string
		code, text string
	}{
		{"binary browser", "browser", websocket.BinaryMessage, "{}", "invalid_frame", "browser control requires JSON text messages"},
		{"malformed browser", "browser", websocket.TextMessage, "{", "invalid_json", "browser control message is invalid"},
		{"binary desktop", "desktop", websocket.BinaryMessage, "{}", "invalid_json", "desktop control requires bounded JSON text messages"},
		{"oversize desktop", "desktop", websocket.TextMessage, strings.Repeat(" ", 64<<10) + "{}", "invalid_json", "desktop control requires bounded JSON text messages"},
		{"negotiated control", "desktop", websocket.TextMessage, `{"type":"control","owner":"manual","expectedEpoch":1}`, "invalid_json", "desktop control requires bounded JSON text messages"},
		{"negotiated input", "desktop", websocket.TextMessage, `{"type":"paste","text":"foo","observationId":"old","control_token":"old"}`, "invalid_json", "desktop control requires bounded JSON text messages"},
		{"ambiguous control", "desktop", websocket.TextMessage, `{"type":"control","owner":"agent","owner":"manual"}`, "invalid_json", "desktop control requires bounded JSON text messages"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := newMemoryPreviewConn(t)
			path := "/v1/machines/local/" + tc.kind + "s/" + tc.kind + "-test/screencast"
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
			if state := host.CachedState(); state.ControlOwner != "agent" || state.ControlEpoch != 1 {
				t.Fatal("invalid message changed control")
			}
		})
	}
}

func TestContainerDesktopRejectsLiveRoutesBeforeUpgrade(t *testing.T) {
	s := newLocalTestServer(t)
	testDesktopSession(t, s, &legacyMockDesktop{})
	const base = "/v1/machines/local/desktops/desktop-test"
	for _, route := range []string{"/screencast", "/snapshot", "/screenshot?maxWidth=640"} {
		resp := authenticatedPreviewRequest(s, http.MethodGet, base+route, nil)
		if resp.Code != http.StatusConflict || !strings.Contains(resp.Body.String(), `"code":"disabled"`) {
			t.Fatalf("%s: %d %s", route, resp.Code, resp.Body)
		}
	}
	conn := newMemoryPreviewConn(t)
	err := s.HandleTunnelWS(conn.ctx, base+"/screencast", nil, conn)
	var failure *tunnel.WSCloseError
	if !errors.As(err, &failure) || failure.Status != websocket.ClosePolicyViolation || failure.Message != "desktop screencast is unavailable" {
		t.Fatalf("tunnel close: %v", err)
	}
	select {
	case <-conn.ready:
		t.Fatal("client received Ready for a container desktop")
	default:
	}
}
