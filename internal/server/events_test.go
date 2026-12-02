package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

func TestTerminalReceiptWaitsForFinalOutput(t *testing.T) {
	req := httptest.NewRequest("GET", "/events", nil)
	w := httptest.NewRecorder()
	reads := 0
	streamEvents(w, req, []int64{0, 0}, []machine.OutputChunk{{}, {}},
		func() (machine.OperationReceipt, error) {
			return machine.OperationReceipt{ID: "op", State: machine.OperationSucceeded}, nil
		},
		func(stream string, offset int64) (machine.OutputChunk, error) {
			reads++
			if stream == "stdout" {
				return machine.OutputChunk{Data: []byte("final"), NextOffset: 5, Complete: true}, nil
			}
			return machine.OutputChunk{Complete: true}, nil
		})
	body := w.Body.String()
	if reads != 2 || strings.Count(body, "event: receipt") != 1 || !strings.Contains(body, "ZmluYWw=") || strings.Index(body, "event: output") > strings.Index(body, "event: receipt") {
		t.Fatalf("terminal receipt preceded final output: reads=%d body=%s", reads, body)
	}
}

func TestEventStreamStopsOnWriteOrFlushFailure(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fault *faultResponseWriter
	}{
		{name: "write", fault: &faultResponseWriter{writeErr: io.ErrClosedPipe}},
		{name: "flush", fault: &faultResponseWriter{flushErr: io.ErrClosedPipe}},
		{name: "deadline", fault: &faultResponseWriter{deadlineErr: errors.New("deadline failure")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			offsets := []int64{7, 3}
			streamEvents(tc.fault, httptest.NewRequest(http.MethodGet, "/events", nil), offsets,
				[]machine.OutputChunk{{Data: []byte("chunk"), NextOffset: 12}, {}},
				func() (machine.OperationReceipt, error) {
					t.Error("queried receipt after failed output delivery")
					return machine.OperationReceipt{}, nil
				},
				func(string, int64) (machine.OutputChunk, error) {
					t.Error("read more output after failed delivery")
					return machine.OutputChunk{}, nil
				})
			if offsets[0] != 7 || offsets[1] != 3 || len(tc.fault.statuses) != 1 || len(tc.fault.deadlines) != 1 {
				t.Fatalf("failure advanced cursors or rewrote HTTP status: offsets=%v writer=%+v", offsets, tc.fault)
			}
		})
	}
}

func TestEventStreamCancellationWhileDraining(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := httptest.NewRequest(http.MethodGet, "/events", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	queries := 0
	streamEvents(w, r, []int64{0, 0}, []machine.OutputChunk{{Data: []byte("first"), NextOffset: 5}, {}},
		func() (machine.OperationReceipt, error) {
			queries++
			cancel()
			return machine.OperationReceipt{State: machine.OperationRunning}, nil
		},
		func(string, int64) (machine.OutputChunk, error) {
			t.Error("read output after request cancellation")
			return machine.OutputChunk{}, nil
		})
	if queries != 1 || strings.Count(w.Body.String(), "event: output") != 1 {
		t.Fatalf("unexpected cancellation behavior: queries=%d body=%q", queries, w.Body.String())
	}
}

func TestEventStreamCancellationWhileIdle(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		streamEvents(w, httptest.NewRequest(http.MethodGet, "/events", nil).WithContext(ctx), []int64{0, 0}, []machine.OutputChunk{{}, {}},
			func() (machine.OperationReceipt, error) {
				cancel()
				return machine.OperationReceipt{State: machine.OperationRunning}, nil
			},
			func(string, int64) (machine.OutputChunk, error) {
				t.Error("read output after idle cancellation")
				return machine.OutputChunk{}, nil
			})
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("idle event stream ignored cancellation")
	}
}

func TestEventStreamReportsReadErrorsAsSSE(t *testing.T) {
	for _, stage := range []string{"output", "query"} {
		t.Run(stage, func(t *testing.T) {
			w := &faultResponseWriter{}
			streamEvents(w, httptest.NewRequest(http.MethodGet, "/events", nil), []int64{0, 0}, []machine.OutputChunk{{}, {}},
				func() (machine.OperationReceipt, error) {
					if stage == "query" {
						return machine.OperationReceipt{}, errors.New("query failed")
					}
					return machine.OperationReceipt{State: machine.OperationSucceeded}, nil
				},
				func(string, int64) (machine.OutputChunk, error) {
					return machine.OutputChunk{}, errors.New("output failed")
				})
			if len(w.statuses) != 1 || w.statuses[0] != http.StatusOK || w.Header().Get("Content-Type") != "text/event-stream" || strings.Count(w.body.String(), "event: error") != 1 || !strings.Contains(w.body.String(), stage+"_failed") {
				t.Fatalf("stream error changed HTTP response: %+v", w)
			}
		})
	}
}
