package client

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func openTestEventStream(t testing.TB, body io.ReadCloser) *EventStream {
	t.Helper()
	c := &Client{base: "http://127.0.0.1", token: "token", http: &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: body}, nil
	})}}
	stream, err := c.Events(t.Context(), "local", "op", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return stream
}

func TestEventStreamNextRetainsEvents(t *testing.T) {
	// Force the scanner to reuse its buffer between the first two data lines.
	wire := ": keepalive\r\n\r\nevent: output\r\n" +
		`data: {"stream":"stdout",` + "\r\n:" + strings.Repeat("x", 4096) + "\r\n" +
		`data:"chunk":{"data":"YWJj","next_offset":3}}` + "\r\n\r\n" +
		`data: {"stream":"stderr","chunk":{"data":"eHl6","next_offset":6}}` + "\n\n"
	stream := openTestEventStream(t, io.NopCloser(strings.NewReader(wire)))
	first, err := stream.Next()
	if err != nil {
		t.Fatal(err)
	}
	second, err := stream.Next()
	if err != nil || second.Stream != "stderr" || second.Chunk == nil || string(second.Chunk.Data) != "xyz" {
		t.Fatalf("second event = %+v, err = %v", second, err)
	}
	if first.Stream != "stdout" || first.Chunk == nil || string(first.Chunk.Data) != "abc" || first.Chunk.NextOffset != 3 {
		t.Fatalf("first event after Next = %+v, chunk = %+v", first, first.Chunk)
	}
	if _, err := stream.Next(); !errors.Is(err, io.EOF) {
		t.Fatalf("end of stream = %v", err)
	}
}

func TestEventStreamNextInvalidData(t *testing.T) {
	wire := "data:\n\n" + `data: {"stream":"std` + "\n" + `data: out"}` + "\n\ndata: {}\n\n"
	stream := openTestEventStream(t, io.NopCloser(strings.NewReader(wire)))
	for _, name := range []string{"empty data", "newline inside JSON string"} {
		var syntaxErr *json.SyntaxError
		if _, err := stream.Next(); !errors.As(err, &syntaxErr) {
			t.Fatalf("%s: expected JSON syntax error, got %v", name, err)
		}
	}
	if _, err := stream.Next(); err != nil {
		t.Fatalf("valid event after invalid data: %v", err)
	}
}

func TestEventStreamNextIncomplete(t *testing.T) {
	for _, tc := range []struct {
		name string
		body io.Reader
		want error
	}{
		{"comment", strings.NewReader(": keepalive\n"), io.EOF},
		{"empty data", strings.NewReader("data:"), io.ErrUnexpectedEOF},
		{"missing separator", strings.NewReader("data: {}\n"), io.ErrUnexpectedEOF},
		{"read error", io.MultiReader(strings.NewReader("data: {}\n"), iotest.ErrReader(io.ErrClosedPipe)), io.ErrClosedPipe},
		{"line too long", strings.NewReader(strings.Repeat("x", maxJSONResponseBytes)), bufio.ErrTooLong},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := openTestEventStream(t, io.NopCloser(tc.body))
			if _, err := stream.Next(); !errors.Is(err, tc.want) {
				t.Fatalf("Next error = %v, want %v", err, tc.want)
			}
		})
	}
}

// Each iteration consumes 2 MiB of output over one in-memory SSE stream.
func BenchmarkEventStreamNext32KiB(b *testing.B) {
	const chunks = 64
	data := bytes.Repeat([]byte("x"), 32<<10)
	var wire bytes.Buffer
	enc := json.NewEncoder(&wire)
	for i := range chunks {
		chunk := &v1.OutputChunk{Data: data, NextOffset: int64((i + 1) * len(data)), Complete: i == chunks-1}
		wire.WriteString("event: output\ndata: ")
		if err := enc.Encode(v1.OutputEvent{Stream: "stdout", Chunk: chunk}); err != nil {
			b.Fatal(err)
		}
		wire.WriteString("\n")
	}
	b.SetBytes(chunks * int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		stream := openTestEventStream(b, io.NopCloser(bytes.NewReader(wire.Bytes())))
		for i := range chunks {
			event, err := stream.Next()
			if err != nil || event.Chunk == nil || len(event.Chunk.Data) != len(data) || event.Chunk.NextOffset != int64((i+1)*len(data)) {
				b.Fatalf("chunk %d: invalid output, err=%v", i, err)
			}
		}
		if err := stream.Close(); err != nil {
			b.Fatal(err)
		}
	}
}
