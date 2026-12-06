package tunnel

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestChunkValidation(t *testing.T) {
	t.Parallel()
	frame := append([]byte{1, 0, 3}, []byte("流")...)
	frame = append(frame, bytes.Repeat([]byte("x"), MaxChunkBytes)...)
	id, data, err := decodeChunk(frame, 1)
	if err != nil || id != "流" || len(data) != MaxChunkBytes {
		t.Fatalf("valid chunk: %s %d %v", id, len(data), err)
	}
	for _, bad := range [][]byte{nil, {1}, {1, 0, 0}, {1, 0, 2, 'x'}, {2, 0, 1, 'x'}, {1, 0, 1, 0xff}, append(append([]byte(nil), frame...), 'x')} {
		if _, _, err := decodeChunk(bad, 1); err == nil {
			t.Errorf("invalid chunk accepted (length=%d)", len(bad))
		}
	}
	maxID := strings.Repeat("x", 65535)
	frame = make([]byte, 3+len(maxID))
	frame[0] = 1
	binary.BigEndian.PutUint16(frame[1:3], uint16(len(maxID)))
	copy(frame[3:], maxID)
	if id, _, err := decodeChunk(frame, 1); err != nil || id != maxID {
		t.Fatal("uint16 ID limit failed: ", err)
	}
}

func TestTunnelRequestValidationAndAuthentication(t *testing.T) {
	t.Parallel()
	for _, frame := range []controlFrame{
		{Method: "CONNECT", Path: "/v1/machines"},
		{Method: "GET", Path: "http://example.com/v1/machines"},
		{Method: "GET", Path: "//example.com/v1/machines"},
		{Method: "POST", Path: "/healthz"},
		{Method: "GET", Path: "/healthz?x=1"},
		{Method: "GET", Path: "/metrics"},
		{Method: "PUT", Path: "/v1/machines/local/file", Headers: http.Header{"Content-Length": {"bad"}}},
	} {
		if _, err := tunnelRequest(context.Background(), frame, io.NopCloser(strings.NewReader("")), "private"); err == nil {
			t.Errorf("invalid HTTP request accepted: %+v", frame)
		}
	}
	if _, err := tunnelRequest(context.Background(), controlFrame{Method: "GET", Path: "/healthz"}, io.NopCloser(strings.NewReader("")), "private"); err != nil {
		t.Fatalf("exact GET /healthz rejected: %v", err)
	}
	req, err := tunnelRequest(context.Background(), controlFrame{Method: "GET", Path: "/v1/machines/local/files?path=sub", Headers: http.Header{
		"authorization": {"Bearer evil"}, "AUTHORIZATION": {"Bearer evil2"}, "Upgrade": {"websocket"}, "X-Trace": {"keep"},
	}}, io.NopCloser(strings.NewReader("")), "private")
	if err != nil || req.Header.Get("Authorization") != "Bearer private" || len(req.Header.Values("Authorization")) != 1 || req.Header.Get("Upgrade") != "" || req.URL.Query().Get("path") != "sub" || req.Header.Get("X-Trace") != "keep" {
		t.Fatalf("request authentication/headers: %+v %v", req, err)
	}
}

func TestSlowRequestQueueIsBoundedAndCancellable(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancelCause(context.Background())
	reader, writer := io.Pipe()
	stream := &requestStream{ctx: ctx, cancel: cancel, reader: reader, writer: writer, chunks: make(chan []byte, 1)}
	defer stream.abort(context.Canceled)
	stream.feed([]byte("first"))
	stream.feed([]byte("overflow"))
	if context.Cause(ctx) == nil || context.Cause(ctx).Error() != "tunnel request body buffer exceeded" {
		t.Fatal("slow consumer did not release its bounded queue")
	}
	if _, err := reader.Read(make([]byte, 1)); err == nil {
		t.Fatal("cancelled body still readable")
	}
	stream.endBody()
	stream.feed([]byte("after end")) // Must not panic by sending on a closed channel.
}
