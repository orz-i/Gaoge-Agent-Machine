package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

type eventOutputReader func(stream string, offset int64, limit int) (machine.OutputChunk, error)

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
	// Check the operation and requested offsets before committing SSE headers.
	receipt, err := s.readReceipt(r.Context(), m, id)
	if err != nil {
		respondError(w, err, nil)
		return
	}
	offsets := []int64{stdout, stderr}
	readOutput := func(stream string, offset int64, limit int) (machine.OutputChunk, error) {
		if m.Backend != "local" {
			limit = eventChunkSize
		}
		return s.readOutput(r.Context(), m, id, stream, offset, limit)
	}
	initial := make([]machine.OutputChunk, len(eventStreams))
	for i, stream := range eventStreams {
		initial[i], err = readOutput(stream, offsets[i], eventChunkSize)
		if err != nil {
			respondError(w, err, nil)
			return
		}
	}
	streamEvents(w, r, offsets, initial, receipt,
		func() (machine.OperationReceipt, error) { return s.readReceipt(r.Context(), m, id) },
		readOutput,
	)
}

func streamEvents(w http.ResponseWriter, r *http.Request, offsets []int64,
	initial []machine.OutputChunk, receipt machine.OperationReceipt,
	readReceipt func() (machine.OperationReceipt, error),
	readOutput eventOutputReader,
) {
	var outputs [len(eventStreams)]eventOutput
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)
	ctrl := http.NewResponseController(w)
	send := func(event string, value v1.OutputEvent) bool {
		return sendEvent(w, ctrl, event, value)
	}
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		progress, allComplete, ok := sendOutputEvents(r.Context(), send, outputs[:], offsets, initial, receipt.Terminal(), readOutput)
		if !ok {
			return
		}
		initial = nil
		// Reuse a successful terminal query while draining. An empty,
		// incomplete read can also mean the backend now reports Unknown.
		if !receipt.Terminal() || (!progress && !allComplete) {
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
		// Drain available data before sending an idle snapshot. Unknown
		// ends the stream only after that snapshot has been delivered.
		if progress {
			continue
		}
		if !send("receipt", v1.OutputEvent{Receipt: &receipt}) || receipt.State == machine.OperationUnknown {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
		}
	}
}

func sendEvent(w http.ResponseWriter, ctrl *http.ResponseController, event string, value v1.OutputEvent) bool {
	data, err := json.Marshal(value)
	if err != nil {
		return false
	}
	if err := setWriteDeadline(w, 10*time.Second); err != nil {
		return false
	}
	if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
		return false
	}
	return ctrl.Flush() == nil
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
	outputs []eventOutput, offsets []int64, initial []machine.OutputChunk,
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
		if initial != nil {
			out.pending = initial[i]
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
