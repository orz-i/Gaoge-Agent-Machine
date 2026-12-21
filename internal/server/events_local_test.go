package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

// Seed a completed local operation without launching a worker. The lowercase
// ID names the same directory on Unix and Windows.
func localEventsStore(t testing.TB, input, stdout []byte) (*Server, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "state")
	ops, err := machine.OpenOperations(machine.OperationConfig{
		Workspace: t.TempDir(), StateDir: root, MachineID: "local", Generation: "1",
	})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "op")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	record, err := json.Marshal(map[string]any{
		"machine_id": "local", "generation": "1",
		"request": machine.OperationRequest{Commands: []machine.Command{{Args: []string{"example"}}}, Input: input},
	})
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{
		"request.json": record,
		"receipt.json": []byte(`{"id":"op","state":"succeeded"}`),
		"stdout":       stdout,
		"stderr":       nil,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return &Server{local: &machine.Local{}, ops: ops}, dir
}

func localEventsRequest(query string) *http.Request {
	r := eventsRequest(query)
	r.SetPathValue("machine", "local")
	return r
}

func TestEventsLocalPreflight(t *testing.T) {
	s, dir := localEventsStore(t, nil, []byte("data"))
	for _, query := range []string{"?stdout_offset=5", "?stderr_offset=1"} {
		w := httptest.NewRecorder()
		s.events(w, localEventsRequest(query))
		if w.Code != http.StatusUnprocessableEntity || w.Header().Get("Content-Type") != "application/json" || !strings.Contains(w.Body.String(), "offset beyond output") {
			t.Fatalf("%s: status %d body %s", query, w.Code, w.Body)
		}
	}
	// Unknown still permits replay of retained output before the last receipt.
	if err := os.WriteFile(filepath.Join(dir, "request.json"), []byte(`{"request":{"input":"!"},"machine_id":"local"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	s.events(w, localEventsRequest("?stdout_offset=1"))
	frames := strings.Split(strings.TrimSuffix(w.Body.String(), "\n\n"), "\n\n")
	if len(frames) != 2 || !strings.HasPrefix(frames[0], "event: output\n") || !strings.HasPrefix(frames[1], "event: receipt\n") {
		t.Fatalf("unexpected replay: %s", w.Body)
	}
	var output, receipt v1.OutputEvent
	if json.Unmarshal([]byte(strings.TrimPrefix(frames[0], "event: output\ndata: ")), &output) != nil ||
		output.Chunk == nil || string(output.Chunk.Data) != "ata" || output.Chunk.NextOffset != 4 || output.Chunk.Complete ||
		json.Unmarshal([]byte(strings.TrimPrefix(frames[1], "event: receipt\ndata: ")), &receipt) != nil ||
		receipt.Receipt == nil || receipt.Receipt.State != machine.OperationUnknown || receipt.Receipt.Error == "" {
		t.Fatalf("incorrect replay after request corruption: %s", w.Body)
	}
}

type firstEventWriter struct {
	faultResponseWriter
	afterFirst func()
}

func (w *firstEventWriter) FlushError() error {
	err := w.faultResponseWriter.FlushError()
	if w.flushes == 1 {
		w.afterFirst()
	}
	return err
}

func TestEventsLocalRevalidatesAfterFirstFrame(t *testing.T) {
	s, dir := localEventsStore(t, nil, bytes.Repeat([]byte("x"), eventChunkSize+1))
	w := &firstEventWriter{afterFirst: func() {
		if err := os.WriteFile(filepath.Join(dir, "request.json"), []byte(`{"machine_id":"other"}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}}
	s.events(w, localEventsRequest(""))
	if w.flushes != 2 || strings.Count(w.body.String(), "event: output\n") != 1 || !strings.Contains(w.body.String(), "output_failed") {
		t.Fatalf("expected one output then a read failure, got %d frames", w.flushes)
	}
	retry := httptest.NewRecorder()
	s.events(retry, localEventsRequest(""))
	if retry.Code != http.StatusConflict || retry.Header().Get("Content-Type") != "application/json" || !strings.Contains(retry.Body.String(), `"code":"conflict"`) {
		t.Fatalf("conflict on reconnect: %d %s", retry.Code, retry.Body)
	}
}

func TestEventsLocalPollAcrossExit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := &faultResponseWriter{}
		offsets := []int64{3, 7}
		initial := []machine.OutputChunk{{Data: []byte("a"), NextOffset: 4}, {Data: []byte("b"), NextOffset: 8}}
		running := machine.OperationReceipt{ID: "op", State: machine.OperationRunning}
		start := time.Now()
		polls, reads := 0, 0
		poll := func(out, diag int64) (machine.OperationReceipt, machine.OutputChunk, machine.OutputChunk, error) {
			polls++
			if out != 4 || diag != 8 || polls > 2 || time.Since(start) != time.Duration(polls-1)*200*time.Millisecond {
				t.Fatalf("poll %d at %v with offsets %d, %d", polls, time.Since(start), out, diag)
			}
			if polls == 1 {
				// The idle snapshot must come from this poll, not preflight.
				idle := running
				idle.StdoutTruncated = true
				return idle, machine.OutputChunk{NextOffset: out}, machine.OutputChunk{NextOffset: diag}, nil
			}
			return machine.OperationReceipt{ID: "op", State: machine.OperationSucceeded},
				machine.OutputChunk{Data: make([]byte, eventChunkSize), NextOffset: out + eventChunkSize},
				machine.OutputChunk{Data: []byte("c"), NextOffset: diag + 1, Complete: true}, nil
		}
		streamEvents(w, localEventsRequest(""), offsets, initial, running, poll,
			func() (machine.OperationReceipt, error) {
				t.Fatal("queried receipt separately from local output")
				return machine.OperationReceipt{}, nil
			},
			func(stream string, offset int64, limit int) (machine.OutputChunk, error) {
				reads++
				if polls != 2 || stream != "stdout" || offset != 4+eventChunkSize || limit != eventReadAhead {
					t.Fatalf("unexpected drain after %d polls: %s at %d, limit %d", polls, stream, offset, limit)
				}
				return machine.OutputChunk{Data: []byte("d"), NextOffset: offset + 1, Complete: true}, nil
			})
		frames := strings.Split(strings.TrimSuffix(w.body.String(), "\n\n"), "\n\n")
		if polls != 2 || reads != 1 || offsets[0] != 5+eventChunkSize || offsets[1] != 9 || len(frames) != 7 {
			t.Fatalf("polls=%d reads=%d offsets=%v frames=%d", polls, reads, offsets, len(frames))
		}
		for i, want := range []string{
			`"stream":"stdout"`, `"stream":"stderr"`, `"stdout_truncated":true`,
			`"stream":"stdout"`, `"stream":"stderr"`, `"stream":"stdout"`, `"state":"succeeded"`,
		} {
			if !strings.Contains(frames[i], want) {
				t.Fatalf("frame %d: want %s, got %.160s", i, want, frames[i])
			}
		}
	})
}

func TestEventsLocalPollRevalidates(t *testing.T) {
	for _, tc := range []struct{ code, file, data string }{
		{"query_failed", "request.json", `{"machine_id":"other"}`},
		{"output_failed", "stderr", ""},
	} {
		t.Run(tc.code, func(t *testing.T) {
			s, dir := localEventsStore(t, nil, make([]byte, eventChunkSize+1))
			// Unknown still polls while retained output is available.
			if err := os.Remove(filepath.Join(dir, "receipt.json")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "stderr"), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
			w := &firstEventWriter{afterFirst: func() {
				if err := os.WriteFile(filepath.Join(dir, tc.file), []byte(tc.data), 0o600); err != nil {
					t.Fatal(err)
				}
			}}
			s.events(w, localEventsRequest("?stderr_offset=1"))
			if w.flushes != 2 || strings.Count(w.body.String(), "event: output\n") != 1 || !strings.Contains(w.body.String(), tc.code) {
				t.Fatalf("expected one output then %s, got %d frames", tc.code, w.flushes)
			}
		})
	}
}

func TestEventsLocalCancelOnIdleReceipt(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w := &firstEventWriter{afterFirst: cancel}
	streamEvents(w, localEventsRequest("").WithContext(ctx), []int64{0, 0}, []machine.OutputChunk{{}, {}},
		machine.OperationReceipt{State: machine.OperationRunning},
		func(int64, int64) (machine.OperationReceipt, machine.OutputChunk, machine.OutputChunk, error) {
			t.Fatal("polled after idle cancellation")
			return machine.OperationReceipt{}, machine.OutputChunk{}, machine.OutputChunk{}, nil
		}, nil, nil)
	if w.flushes != 1 || !strings.HasPrefix(w.body.String(), "event: receipt\n") {
		t.Fatalf("unexpected events on cancellation: %s", w.body.String())
	}
}

func BenchmarkEventsLocalReplay(b *testing.B) {
	for _, tc := range []struct {
		name  string
		input int
	}{
		{"no_stdin", 0},
		{"stdin_1MiB", 1 << 20},
	} {
		b.Run(tc.name, func(b *testing.B) {
			s, _ := localEventsStore(b, make([]byte, tc.input), make([]byte, 64))
			r := localEventsRequest("")
			for b.Loop() {
				w := &faultResponseWriter{}
				s.events(w, r)
				if w.writes != 2 || w.flushes != 2 {
					b.Fatal("expected output and final receipt")
				}
			}
		})
	}
}
