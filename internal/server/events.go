package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

var eventStreams = [...]string{"stdout", "stderr"}

const (
	eventChunkSize = 32 << 10
	eventReadAhead = 256 << 10
)

type (
	eventOutputReader func(stream string, offset int64, limit int) (machine.OutputChunk, error)
	eventPoll         func(stdout, stderr int64) (machine.OperationReceipt, machine.OutputChunk, machine.OutputChunk, error)
)

// Events streams bounded output chunks and the observed operation receipt.
// The two byte offsets are the reconnect cursors; no server-owned event
// journal or replay queue is needed.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	m, id, ok := s.operationTarget(w, r)
	if !ok {
		return
	}
	stdout, e := number(r, "stdout_offset", 0)
	stderr, e2 := number(r, "stderr_offset", 0)
	if e != nil || e2 != nil {
		fail(w, 400, "invalid_range", errors.New("invalid output offset"), nil)
		return
	}
	readReceipt := func() (machine.OperationReceipt, error) {
		return s.readReceipt(r.Context(), m, id)
	}
	readOutput := func(stream string, offset int64, limit int) (machine.OutputChunk, error) {
		if m.Backend != "local" {
			limit = eventChunkSize
		}
		return s.readOutput(r.Context(), m, id, stream, offset, limit)
	}
	// Preflight both offsets before committing SSE headers. Every local poll
	// validates the stored request (including stdin) once for both streams.
	offsets := []int64{stdout, stderr}
	initial := make([]machine.OutputChunk, len(eventStreams))
	var poll eventPoll
	var receipt machine.OperationReceipt
	var err error
	if m.Backend == "local" {
		poll = func(stdout, stderr int64) (machine.OperationReceipt, machine.OutputChunk, machine.OutputChunk, error) {
			return s.ops.QueryWithOutput(r.Context(), id, stdout, stderr, eventChunkSize)
		}
		receipt, initial[0], initial[1], err = poll(stdout, stderr)
	} else {
		receipt, err = readReceipt()
		for i, stream := range eventStreams {
			if err != nil {
				break
			}
			initial[i], err = readOutput(stream, offsets[i], eventChunkSize)
		}
	}
	if err != nil {
		respondError(w, err, nil)
		return
	}
	streamEvents(w, r, offsets, initial, receipt, poll, readReceipt, readOutput)
}

func streamEvents(w http.ResponseWriter, r *http.Request, offsets []int64,
	batch []machine.OutputChunk, receipt machine.OperationReceipt, poll eventPoll,
	readReceipt func() (machine.OperationReceipt, error),
	readOutput eventOutputReader,
) {
	var outputs [len(eventStreams)]eventOutput
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)
	send := newEventSender(r.Context(), w)
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	chunks := batch
	for {
		progress, allComplete, ok := sendOutputEvents(r.Context(), send, outputs[:], offsets, chunks, receipt.Terminal(), readOutput)
		if !ok {
			return
		}
		clear(chunks) // Reuse the slots without retaining the output buffers.
		chunks = nil
		// Only containers need a separate receipt after reading live output.
		// Recheck a terminal receipt if the drain stalls (possibly Unknown).
		refresh := poll == nil
		if receipt.Terminal() {
			refresh = !progress && !allComplete
		}
		if refresh {
			var err error
			receipt, err = readReceipt()
			if err != nil {
				send("error", v1.OutputEvent{Error: &v1.Error{Code: "query_failed", Message: err.Error()}})
				return
			}
		}
		if receipt.Terminal() {
			if allComplete {
				send("receipt", v1.OutputEvent{Receipt: &receipt})
				return
			}
			// The command can finish between the output reads and the
			// receipt query. Drain its final bytes before publishing exit.
			continue
		}
		// Drain available data immediately. Only an idle round publishes its
		// snapshot and waits for the next tick.
		if !progress && !sendIdleReceipt(r.Context(), send, &receipt, tick.C) {
			return
		}
		if poll != nil {
			var err error
			chunks = batch
			receipt, chunks[0], chunks[1], err = poll(offsets[0], offsets[1])
			if err != nil {
				// QueryWithOutput returns the observed receipt on output errors.
				code := "output_failed"
				if receipt.ID == "" {
					code = "query_failed"
				}
				send("error", v1.OutputEvent{Error: &v1.Error{Code: code, Message: err.Error()}})
				return
			}
		}
	}
}

func sendIdleReceipt(ctx context.Context, send func(string, v1.OutputEvent) bool, receipt *machine.OperationReceipt, tick <-chan time.Time) bool {
	if !send("receipt", v1.OutputEvent{Receipt: receipt}) || receipt.State == machine.OperationUnknown {
		return false
	}
	select {
	case <-ctx.Done():
		return false
	case <-tick:
		return ctx.Err() == nil
	}
}

// Reuse one frame buffer per stream. A single Write also keeps a full output
// frame in one tunnel chunk instead of sending the SSE delimiters separately.
func newEventSender(ctx context.Context, w http.ResponseWriter) func(string, v1.OutputEvent) bool {
	frame := bytes.NewBuffer(make([]byte, 0, 256))
	enc := json.NewEncoder(frame)
	ctrl := http.NewResponseController(w)
	var payload v1.OutputEvent // Give Encode a stable address across frames.
	return func(event string, value v1.OutputEvent) bool {
		frame.Reset()
		frame.WriteString("event: ")
		frame.WriteString(event)
		frame.WriteString("\ndata: ")
		payload = value
		err := enc.Encode(&payload)
		payload = v1.OutputEvent{} // Release the read-ahead buffer while idle.
		if err != nil {
			return false
		}
		frame.WriteByte('\n') // Encode already terminated the data line.
		if ctx.Err() != nil || setWriteDeadline(w, 10*time.Second) != nil {
			return false
		}
		n, err := w.Write(frame.Bytes())
		return err == nil && n == frame.Len() && ctrl.Flush() == nil
	}
}

// Keep at most one local read per stream. Only its last frame inherits the
// backend's Complete flag and final offset. Alternate streams as usual.
type eventOutput struct {
	pending        machine.OutputChunk
	full, complete bool
}

func (out *eventOutput) frame(offset int64) machine.OutputChunk {
	chunk := out.pending
	if len(chunk.Data) > eventChunkSize {
		out.pending.Data = chunk.Data[eventChunkSize:]
		chunk = machine.OutputChunk{Data: chunk.Data[:eventChunkSize], NextOffset: offset + eventChunkSize}
	} else {
		out.pending.Data = nil
	}
	out.full = len(chunk.Data) == eventChunkSize
	out.complete = chunk.Complete
	return chunk
}

func sendOutputEvents(ctx context.Context, send func(string, v1.OutputEvent) bool,
	outputs []eventOutput, offsets []int64, chunks []machine.OutputChunk,
	terminal bool, readOutput eventOutputReader,
) (progress, allComplete, ok bool) {
	allComplete = true
	for i, stream := range eventStreams {
		if ctx.Err() != nil {
			return progress, false, false
		}
		out := &outputs[i]
		if out.complete {
			continue
		}
		if chunks != nil {
			out.pending = chunks[i]
		} else if len(out.pending.Data) == 0 {
			// Each local read revalidates the whole request, including stdin.
			// Batch only after a full frame and a known terminal receipt.
			limit := eventChunkSize
			if terminal && out.full {
				limit = eventReadAhead
			}
			var err error
			out.pending, err = readOutput(stream, offsets[i], limit)
			if err != nil {
				send("error", v1.OutputEvent{Error: &v1.Error{Code: "output_failed", Message: err.Error()}})
				return progress, false, false
			}
		}
		chunk := out.frame(offsets[i])
		if len(chunk.Data) > 0 {
			if ctx.Err() != nil || !send("output", v1.OutputEvent{Stream: stream, Chunk: &chunk}) {
				return progress, false, false
			}
			offsets[i] = chunk.NextOffset
			progress = true
		}
		allComplete = allComplete && chunk.Complete
	}
	return progress, allComplete, ctx.Err() == nil
}
