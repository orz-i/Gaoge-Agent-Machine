package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

type eventsBackend struct {
	operationRequestBackend
	stdout, stderr                    []byte
	queries, stdoutReads, stderrReads int
	maxLimit                          int
	queryErr                          error
}

func (b *eventsBackend) QueryOperation(context.Context, string, string) (machine.OperationReceipt, error) {
	b.queries++
	return b.receipt, b.queryErr
}

func (b *eventsBackend) ReadOperationOutput(_ context.Context, _, _, stream string, offset int64, limit int) (machine.OutputChunk, error) {
	b.maxLimit = max(b.maxLimit, limit)
	var data []byte
	switch stream {
	case "stdout":
		b.stdoutReads++
		data = b.stdout
	case "stderr":
		b.stderrReads++
		data = b.stderr
	default:
		return machine.OutputChunk{}, errors.New("unexpected stream")
	}
	if offset < 0 || offset > int64(len(data)) {
		return machine.OutputChunk{}, errors.New("offset beyond output")
	}
	next := min(offset+int64(limit), int64(len(data)))
	return machine.OutputChunk{Data: data[offset:next], NextOffset: next, Complete: b.receipt.Terminal() && next == int64(len(data))}, nil
}

func eventsRequest(query string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/events"+query, nil)
	r.SetPathValue("machine", strings.Repeat("a", 64))
	r.SetPathValue("operation", "op")
	return r
}

// Measure steady-state delivery with deadline and flush support. Reuse the
// destination buffer so that each Write copies the frame without retaining it.
func BenchmarkSendEvent(b *testing.B) {
	for _, tc := range []struct {
		name string
		size int
	}{
		{"64B", 64},
		{"32KiB", eventChunkSize},
	} {
		b.Run(tc.name, func(b *testing.B) {
			w := &faultResponseWriter{}
			w.WriteHeader(http.StatusOK)
			send := newEventSender(b.Context(), w)
			event := v1.OutputEvent{Stream: "stdout", Chunk: &machine.OutputChunk{
				Data: make([]byte, tc.size), NextOffset: int64(tc.size),
			}}
			b.SetBytes(int64(tc.size))
			for b.Loop() {
				w.body.Reset()
				w.deadlines = w.deadlines[:0]
				if !send("output", event) {
					b.Fatal("send failed")
				}
			}
			b.ReportMetric(float64(w.writes)/float64(b.N), "writes/op")
			b.ReportMetric(float64(w.flushes)/float64(b.N), "flushes/op")
		})
	}
}

// Count backend calls including HTTP preflight. The in-memory backend omits
// the file access or guest execution that each call would normally require.
func BenchmarkEventsCompleted(b *testing.B) {
	for _, tc := range []struct {
		name           string
		stdout, stderr int
	}{
		{"empty", 0, 0},
		{"stdout_1MiB", 1 << 20, 0},
		{"both_1MiB", 1 << 20, 1 << 20},
	} {
		b.Run(tc.name, func(b *testing.B) {
			backend := &eventsBackend{stdout: make([]byte, tc.stdout), stderr: make([]byte, tc.stderr)}
			backend.receipt = machine.OperationReceipt{ID: "op", State: machine.OperationSucceeded}
			s := &Server{docker: backend}
			r := eventsRequest("")
			for b.Loop() {
				w := httptest.NewRecorder()
				w.Body = nil // Discard the encoded SSE payload.
				s.events(w, r)
			}
			b.ReportMetric(float64(backend.queries)/float64(b.N), "queries/op")
			b.ReportMetric(float64(backend.stdoutReads)/float64(b.N), "stdout/op")
			b.ReportMetric(float64(backend.stderrReads)/float64(b.N), "stderr/op")
		})
	}
}
