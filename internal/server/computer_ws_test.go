package server

import (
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
