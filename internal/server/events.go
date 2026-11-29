package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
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
	// Check the operation and requested offsets before committing SSE headers.
	if _, err := s.readReceipt(r.Context(), m, id); err != nil {
		respondError(w, err, nil)
		return
	}
	offsets := []int64{stdout, stderr}
	streams := []string{"stdout", "stderr"}
	const limit = 32 << 10
	initial := make([]machine.OutputChunk, 2)
	for i, stream := range streams {
		var err error
		initial[i], err = s.readOutput(r.Context(), m, id, stream, offsets[i], limit)
		if err != nil {
			respondError(w, err, nil)
			return
		}
	}
	streamEvents(w, r, offsets, initial,
		func() (machine.OperationReceipt, error) { return s.readReceipt(r.Context(), m, id) },
		func(stream string, offset int64) (machine.OutputChunk, error) {
			return s.readOutput(r.Context(), m, id, stream, offset, limit)
		},
	)
}

func streamEvents(w http.ResponseWriter, r *http.Request, offsets []int64, initial []machine.OutputChunk,
	readReceipt func() (machine.OperationReceipt, error),
	readOutput func(string, int64) (machine.OutputChunk, error),
) {
	streams := []string{"stdout", "stderr"}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(200)
	ctrl := http.NewResponseController(w)
	send := func(event string, value v1.OutputEvent) bool {
		data, err := json.Marshal(value)
		if err != nil {
			return false
		}
		_ = ctrl.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
			return false
		}
		return ctrl.Flush() == nil
	}
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	first := true
	for {
		progress := false
		allComplete := true
		for i, stream := range streams {
			chunk := initial[i]
			if !first {
				var err error
				chunk, err = readOutput(stream, offsets[i])
				if err != nil {
					send("error", v1.OutputEvent{Error: &v1.Error{Code: "output_failed", Message: err.Error()}})
					return
				}
			}
			if len(chunk.Data) > 0 {
				if !send("output", v1.OutputEvent{Stream: stream, Chunk: &chunk}) {
					return
				}
				offsets[i] = chunk.NextOffset
				progress = true
			}
			allComplete = allComplete && chunk.Complete
		}
		first = false
		receipt, err := readReceipt()
		if err != nil {
			send("error", v1.OutputEvent{Error: &v1.Error{Code: "query_failed", Message: err.Error()}})
			return
		}
		if receipt.Terminal() {
			if allComplete {
				send("receipt", v1.OutputEvent{Receipt: &receipt})
				return
			}
			// The command can finish between the output reads and the
			// receipt query. Drain its final bytes before publishing exit.
			if r.Context().Err() != nil {
				return
			}
			continue
		}
		if receipt.State == machine.OperationUnknown && !progress {
			send("receipt", v1.OutputEvent{Receipt: &receipt})
			return
		}
		// Drain available data before waiting; send receipt snapshots while idle.
		if progress {
			continue
		}
		if !send("receipt", v1.OutputEvent{Receipt: &receipt}) {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
		}
	}
}
