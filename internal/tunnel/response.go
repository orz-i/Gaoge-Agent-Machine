package tunnel

import (
	"context"
	"encoding/binary"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

type responseWriter struct {
	connection *connection
	id         string
	ctx        context.Context
	header     http.Header
	initial    http.Header
	started    bool
	err        error
	deadline   time.Time
}

func newResponseWriter(conn *connection, id string, ctx context.Context) *responseWriter {
	return &responseWriter{connection: conn, id: id, ctx: ctx, header: make(http.Header)}
}

func (w *responseWriter) Header() http.Header { return w.header }

func trailerNames(h http.Header) []string {
	var names []string
	for _, value := range h.Values("Trailer") {
		for _, key := range strings.Split(value, ",") {
			if key = strings.TrimSpace(key); key != "" {
				names = append(names, http.CanonicalHeaderKey(key))
			}
		}
	}
	return names
}

func (w *responseWriter) WriteHeader(status int) {
	if w.started || (status >= 100 && status < 200) {
		return
	}
	if status < 200 || status > 999 {
		panic("invalid tunnel HTTP response status")
	}
	w.started = true
	w.initial = w.header.Clone()
	for _, key := range trailerNames(w.initial) {
		w.initial.Del(key)
	}
	for key := range w.initial {
		if strings.HasPrefix(key, http.TrailerPrefix) {
			delete(w.initial, key)
		}
	}
	w.err = w.connection.send(responseStart{Type: "res_start", StreamID: w.id, Status: status, Headers: w.initial}, w.deadline)
}

func (w *responseWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	if !w.started {
		if w.header.Get("Content-Type") == "" && len(p) != 0 {
			w.header.Set("Content-Type", http.DetectContentType(p))
		}
		w.WriteHeader(http.StatusOK)
	}
	if w.err != nil {
		return 0, w.err
	}
	n := 0
	for len(p) > 0 {
		if err := w.ctx.Err(); err != nil {
			return n, err
		}
		size := min(len(p), MaxChunkBytes)
		frame := make([]byte, 3+len(w.id)+size)
		frame[0] = 2
		binary.BigEndian.PutUint16(frame[1:3], uint16(len(w.id)))
		copy(frame[3:], w.id)
		copy(frame[3+len(w.id):], p[:size])
		if w.err = w.connection.write(websocket.BinaryMessage, frame, w.deadline); w.err != nil {
			return n, w.err
		}
		n += size
		p = p[size:]
	}
	return n, nil
}

func (w *responseWriter) FlushError() error {
	if !w.started {
		w.WriteHeader(http.StatusOK)
	}
	return w.err
}

func (w *responseWriter) Flush() {
	w.FlushError() //nolint:errcheck // http.Flusher cannot return an error; FlushError caches it and closes the connection through the writer.
}

func (w *responseWriter) SetWriteDeadline(deadline time.Time) error {
	w.deadline = deadline
	return nil
}

func (w *responseWriter) finish(message string) {
	if !w.started {
		w.WriteHeader(http.StatusOK)
	}
	trailers := make(http.Header)
	for _, key := range trailerNames(w.initial) {
		if values := w.header.Values(key); len(values) > 0 {
			trailers[key] = append([]string(nil), values...)
		}
	}
	for key, values := range w.header {
		if name, ok := strings.CutPrefix(key, http.TrailerPrefix); ok {
			trailers[http.CanonicalHeaderKey(name)] = append([]string(nil), values...)
		}
	}
	if w.err == nil {
		w.err = w.connection.send(responseEnd{Type: "res_end", StreamID: w.id, Trailers: trailers, Error: message}, w.deadline)
	}
}
