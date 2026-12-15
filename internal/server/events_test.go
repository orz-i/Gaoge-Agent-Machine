package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

func TestEventSenderFrames(t *testing.T) {
	w := &faultResponseWriter{}
	send := newEventSender(t.Context(), w)
	for i, tc := range []struct {
		name  string
		value v1.OutputEvent
	}{
		{"output", v1.OutputEvent{Stream: "stdout", Chunk: &machine.OutputChunk{
			Data: bytes.Repeat([]byte{0, 0xff}, eventChunkSize/2), NextOffset: 1 << 40,
		}}},
		{"output", v1.OutputEvent{Stream: "stderr", Chunk: &machine.OutputChunk{Data: []byte("\n"), NextOffset: 1, Complete: true}}},
		{"receipt", v1.OutputEvent{Receipt: &machine.OperationReceipt{ID: "<op>&", State: machine.OperationSucceeded}}},
		{"error", v1.OutputEvent{Error: &v1.Error{Code: "query_failed", Message: "bad\r\ndata: <&>\xff"}}},
	} {
		data, err := json.Marshal(tc.value)
		if err != nil {
			t.Fatal(err)
		}
		w.body.Reset()
		start := time.Now()
		if !send(tc.name, tc.value) || w.writes != i+1 || w.flushes != i+1 || len(w.deadlines) != i+1 {
			t.Fatalf("frame %d: writes=%d flushes=%d deadlines=%d", i, w.writes, w.flushes, len(w.deadlines))
		}
		if d := w.deadlines[i]; d.Before(start.Add(10*time.Second)) || d.After(time.Now().Add(10*time.Second)) {
			t.Fatalf("frame %d: incorrect write deadline %v", i, d)
		}
		if w.body.String() != "event: "+tc.name+"\ndata: "+string(data)+"\n\n" {
			t.Fatalf("frame %d differs from the SSE wire format", i)
		}
	}
}

func TestEventSenderEncodingFailure(t *testing.T) {
	w := &faultResponseWriter{}
	send := newEventSender(t.Context(), w)
	invalid := machine.OperationReceipt{AcceptedAt: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}
	if send("receipt", v1.OutputEvent{Receipt: &invalid}) || w.writes != 0 || w.flushes != 0 || len(w.deadlines) != 0 {
		t.Fatal("sent a partial frame after JSON encoding failed")
	}
}

func TestEventsCompletedReconnect(t *testing.T) {
	const size = 32 << 10
	x := bytes.Repeat([]byte("x"), size)
	y := bytes.Repeat([]byte{0xff, 0}, size/2)
	backend := &eventsBackend{
		stdout: []byte("old" + string(x) + string(y) + "last"),
		stderr: []byte("ab" + string(y) + string(x) + "err"),
	}
	backend.receipt = machine.OperationReceipt{ID: "op", State: machine.OperationFailed, Error: "exit 7"}
	s := &Server{docker: backend}
	w := &firstEventWriter{afterFirst: func() {
		if backend.maxLimit != size || backend.stdoutReads != 1 || backend.stderrReads != 1 {
			t.Fatalf("before first flush: limit=%d stdout=%d stderr=%d", backend.maxLimit, backend.stdoutReads, backend.stderrReads)
		}
	}}
	s.events(w, eventsRequest("?stdout_offset=3&stderr_offset=2"))
	if backend.queries != 1 || backend.stdoutReads != 2 || backend.stderrReads != 2 || backend.maxLimit > 256<<10 {
		t.Fatalf("queries=%d stdout=%d stderr=%d limit=%d", backend.queries, backend.stdoutReads, backend.stderrReads, backend.maxLimit)
	}
	frames := strings.Split(strings.TrimSuffix(w.body.String(), "\n\n"), "\n\n")
	if len(frames) != 7 {
		t.Fatalf("got %d events, want six output chunks then a receipt", len(frames))
	}
	for i, want := range []struct {
		stream string
		data   []byte
		next   int64
		done   bool
	}{
		{"stdout", x, 3 + size, false},
		{"stderr", y, 2 + size, false},
		{"stdout", y, 3 + 2*size, false},
		{"stderr", x, 2 + 2*size, false},
		{"stdout", []byte("last"), 7 + 2*size, true},
		{"stderr", []byte("err"), 5 + 2*size, true},
	} {
		payload, ok := strings.CutPrefix(frames[i], "event: output\ndata: ")
		var e v1.OutputEvent
		if !ok || json.Unmarshal([]byte(payload), &e) != nil || e.Stream != want.stream || e.Chunk == nil ||
			!bytes.Equal(e.Chunk.Data, want.data) || e.Chunk.NextOffset != want.next || e.Chunk.Complete != want.done {
			t.Fatalf("unexpected output frame %d for %s", i, want.stream)
		}
	}
	if !strings.HasPrefix(frames[6], "event: receipt\n") || !strings.Contains(frames[6], `"error":"exit 7"`) {
		t.Fatalf("missing failed receipt: %s", frames[6])
	}
}

func TestEventStreamTerminalReadAhead(t *testing.T) {
	const size = 32 << 10
	// Resume at unequal offsets. Stdout crosses a read-ahead boundary,
	// stderr ends on a full frame inside the first read-ahead window.
	backend := &eventsBackend{
		stdout: bytes.Repeat([]byte("abc"), 3*size+2),  // 3 skipped + 9 frames + 3 bytes
		stderr: bytes.Repeat([]byte("de"), 3*size/2+4), // 8 skipped + 3 frames
	}
	backend.receipt.State = machine.OperationSucceeded
	offsets := []int64{3, 8}
	read := func(stream string, offset int64, limit int) (machine.OutputChunk, error) {
		return backend.ReadOperationOutput(t.Context(), "", "op", stream, offset, limit)
	}
	initial := make([]machine.OutputChunk, 2)
	for i, stream := range eventStreams {
		var err error
		if initial[i], err = read(stream, offsets[i], size); err != nil {
			t.Fatal(err)
		}
	}
	var outputs [2]eventOutput
	for round := range 10 {
		wantFrames := 1
		if round < 3 {
			wantFrames = 2
		}
		frames := 0
		send := func(event string, e v1.OutputEvent) bool {
			i := frames
			frames++
			data := [2][]byte{backend.stdout, backend.stderr}[i]
			next := min(offsets[i]+size, int64(len(data)))
			if event != "output" || e.Stream != eventStreams[i] || e.Chunk == nil ||
				e.Chunk.NextOffset != next || e.Chunk.Complete != (next == int64(len(data))) ||
				!bytes.Equal(e.Chunk.Data, data[offsets[i]:next]) {
				t.Fatalf("unexpected frame in round %d, stream %s, offset %d", round, e.Stream, offsets[i])
			}
			return true
		}
		progress, done, ok := sendOutputEvents(t.Context(), send, outputs[:], offsets, initial, true, read)
		initial = nil
		if !ok || !progress || done != (round == 9) || frames != wantFrames {
			t.Fatalf("round=%d frames=%d done=%t ok=%t", round, frames, done, ok)
		}
	}
	if backend.stdoutReads != 3 || backend.stderrReads != 2 || backend.maxLimit > 256<<10 {
		t.Fatalf("stdout reads=%d stderr reads=%d limit=%d", backend.stdoutReads, backend.stderrReads, backend.maxLimit)
	}
}

func TestEventStreamNoReadAheadBeforeTerminal(t *testing.T) {
	for _, state := range []machine.OperationState{machine.OperationRunning, machine.OperationUnknown} {
		t.Run(string(state), func(t *testing.T) {
			w := httptest.NewRecorder()
			first := machine.OutputChunk{Data: make([]byte, eventChunkSize), NextOffset: eventChunkSize}
			streamEvents(w, eventsRequest(""), []int64{0, 0}, []machine.OutputChunk{first, {}},
				machine.OperationReceipt{State: state}, nil,
				func() (machine.OperationReceipt, error) { return machine.OperationReceipt{State: state}, nil },
				func(_ string, _ int64, limit int) (machine.OutputChunk, error) {
					if limit != 32<<10 {
						t.Fatalf("non-terminal read limit = %d", limit)
					}
					return machine.OutputChunk{}, io.ErrUnexpectedEOF
				})
			if !strings.Contains(w.Body.String(), "output_failed") {
				t.Fatal("missing output error after first frame")
			}
		})
	}
}

func TestEventsPreflightErrors(t *testing.T) {
	for _, tc := range []struct {
		name, query string
		err         error
		status      int
		code        string
	}{
		{"invalid offset", "?stdout_offset=-1", nil, 400, "invalid_range"},
		{"receipt with error", "", context.DeadlineExceeded, 504, "timeout"},
		{"past stderr end", "?stderr_offset=1", nil, 422, "operation_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			backend := &eventsBackend{stdout: []byte("before error"), queryErr: tc.err}
			backend.receipt = machine.OperationReceipt{ID: "op", State: machine.OperationSucceeded}
			s := &Server{docker: backend}
			w := httptest.NewRecorder()
			s.events(w, eventsRequest(tc.query))
			var e v1.Error
			if w.Code != tc.status || w.Header().Get("Content-Type") != "application/json" || json.Unmarshal(w.Body.Bytes(), &e) != nil || e.Code != tc.code {
				t.Fatalf("unexpected preflight response: %d %s", w.Code, w.Body)
			}
		})
	}
}

func TestTerminalReceiptWaitsForFinalOutput(t *testing.T) {
	req := httptest.NewRequest("GET", "/events", nil)
	w := httptest.NewRecorder()
	reads, queries := 0, 0
	streamEvents(w, req, []int64{0, 0}, []machine.OutputChunk{{}, {}},
		machine.OperationReceipt{State: machine.OperationRunning}, nil,
		func() (machine.OperationReceipt, error) {
			queries++
			return machine.OperationReceipt{ID: "op", State: machine.OperationSucceeded}, nil
		},
		func(stream string, offset int64, limit int) (machine.OutputChunk, error) {
			reads++
			if limit != 32<<10 {
				t.Fatalf("read ahead after empty frame: limit=%d", limit)
			}
			if stream == "stdout" {
				return machine.OutputChunk{Data: []byte("final"), NextOffset: 5, Complete: true}, nil
			}
			return machine.OutputChunk{Complete: true}, nil
		})
	body := w.Body.String()
	if queries != 1 || reads != 2 || strings.Count(body, "event: receipt") != 1 || !strings.Contains(body, "ZmluYWw=") || strings.Index(body, "event: output") > strings.Index(body, "event: receipt") {
		t.Fatalf("unexpected terminal drain: queries=%d reads=%d body=%s", queries, reads, body)
	}
}

func TestEventStreamUnknownAfterOutput(t *testing.T) {
	for _, state := range []machine.OperationState{machine.OperationUnknown, machine.OperationCancelled} {
		t.Run(string(state), func(t *testing.T) {
			w := httptest.NewRecorder()
			offsets := []int64{3, 7}
			reads := 0
			streamEvents(w, eventsRequest(""), offsets, []machine.OutputChunk{{Data: []byte("a"), NextOffset: 4}, {}},
				machine.OperationReceipt{State: state}, nil,
				func() (machine.OperationReceipt, error) {
					return machine.OperationReceipt{State: machine.OperationUnknown, Error: "lost worker"}, nil
				},
				func(stream string, offset int64, _ int) (machine.OutputChunk, error) {
					reads++
					if reads > 4 {
						t.Fatal("continued polling after Unknown and no progress")
					}
					if stream == "stderr" && offset == 7 {
						return machine.OutputChunk{Data: []byte("b"), NextOffset: 8}, nil
					}
					return machine.OutputChunk{NextOffset: offset}, nil
				})
			body := w.Body.String()
			if offsets[0] != 4 || offsets[1] != 8 || strings.Count(body, "event: output") != 2 ||
				strings.Count(body, "event: receipt") != 1 || !strings.Contains(body, "lost worker") {
				t.Fatalf("offsets=%v events=%s", offsets, body)
			}
		})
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
				machine.OperationReceipt{State: machine.OperationRunning}, nil,
				func() (machine.OperationReceipt, error) {
					t.Error("queried receipt after failed output delivery")
					return machine.OperationReceipt{}, nil
				},
				func(string, int64, int) (machine.OutputChunk, error) {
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
		machine.OperationReceipt{State: machine.OperationRunning}, nil,
		func() (machine.OperationReceipt, error) {
			queries++
			cancel()
			return machine.OperationReceipt{State: machine.OperationRunning}, nil
		},
		func(string, int64, int) (machine.OutputChunk, error) {
			t.Error("read output after request cancellation")
			return machine.OutputChunk{}, nil
		})
	if queries != 1 || strings.Count(w.Body.String(), "event: output") != 1 {
		t.Fatalf("unexpected cancellation behavior: queries=%d body=%q", queries, w.Body.String())
	}
}

func TestEventStreamCancellationBetweenStreams(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w := httptest.NewRecorder()
	reads := 0
	offsets := []int64{0, 0}
	first := machine.OutputChunk{Data: make([]byte, eventChunkSize), NextOffset: eventChunkSize}
	streamEvents(w, eventsRequest("").WithContext(ctx), offsets, []machine.OutputChunk{first, {}},
		machine.OperationReceipt{State: machine.OperationSucceeded}, nil,
		func() (machine.OperationReceipt, error) {
			t.Fatal("unexpected receipt query while draining")
			return machine.OperationReceipt{}, nil
		},
		func(_ string, offset int64, limit int) (machine.OutputChunk, error) {
			reads++
			cancel()
			return machine.OutputChunk{Data: make([]byte, limit), NextOffset: offset + int64(limit), Complete: true}, nil
		})
	if reads != 1 || offsets[0] != eventChunkSize || strings.Contains(w.Body.String(), "event: receipt") {
		t.Fatalf("continued after client cancellation: reads=%d offsets=%v", reads, offsets)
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
			machine.OperationReceipt{State: machine.OperationRunning}, nil,
			func() (machine.OperationReceipt, error) {
				cancel()
				return machine.OperationReceipt{State: machine.OperationRunning}, nil
			},
			func(string, int64, int) (machine.OutputChunk, error) {
				t.Error("read output after idle cancellation")
				return machine.OutputChunk{}, nil
			})
	}()
	select {
	case <-done:
		if w.Body.Len() != 0 || w.Flushed {
			t.Fatal("sent an idle snapshot after cancellation")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("idle event stream ignored cancellation")
	}
}

func TestEventStreamReportsReadErrorsAsSSE(t *testing.T) {
	for _, stage := range []string{"output", "query"} {
		t.Run(stage, func(t *testing.T) {
			w := &faultResponseWriter{}
			streamEvents(w, httptest.NewRequest(http.MethodGet, "/events", nil), []int64{0, 0}, []machine.OutputChunk{{}, {}},
				machine.OperationReceipt{State: machine.OperationRunning}, nil,
				func() (machine.OperationReceipt, error) {
					if stage == "query" {
						return machine.OperationReceipt{State: machine.OperationSucceeded}, errors.New("query failed")
					}
					return machine.OperationReceipt{State: machine.OperationSucceeded}, nil
				},
				func(string, int64, int) (machine.OutputChunk, error) {
					return machine.OutputChunk{Complete: true}, errors.New("output failed")
				})
			if len(w.statuses) != 1 || w.statuses[0] != http.StatusOK || w.Header().Get("Content-Type") != "text/event-stream" || strings.Count(w.body.String(), "event: error") != 1 || !strings.Contains(w.body.String(), stage+"_failed") {
				t.Fatalf("stream error changed HTTP response: %+v", w)
			}
		})
	}
}
