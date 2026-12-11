package client

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"strconv"
	"strings"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// EventStream reads the server's bounded JSON SSE messages. Reconnect by
// calling Events again with the last offsets actually consumed by the caller.
type EventStream struct {
	body io.ReadCloser
	scan *bufio.Scanner
}

func (c *Client) Events(ctx context.Context, mid, id string, stdoutOffset, stderrOffset int64) (*EventStream, error) {
	path := qp(op(mid, id)+"/events", url.Values{"stdout_offset": {strconv.FormatInt(stdoutOffset, 10)}, "stderr_offset": {strconv.FormatInt(stderrOffset, 10)}})
	resp, err := c.request(ctx, "GET", path, "", nil)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		return nil, errors.Join(errors.New("GAM returned non-SSE content"), resp.Body.Close())
	}
	scan := bufio.NewScanner(resp.Body)
	scan.Buffer(make([]byte, 4096), maxJSONResponseBytes)
	return &EventStream{body: resp.Body, scan: scan}, nil
}

func (s *EventStream) Close() error { return s.body.Close() }

func (s *EventStream) Next() (v1.OutputEvent, error) {
	var e v1.OutputEvent
	var lines []string
	for s.scan.Scan() {
		line := s.scan.Text()
		if line == "" {
			if len(lines) == 0 {
				continue
			}
			err := json.Unmarshal([]byte(strings.Join(lines, "\n")), &e)
			return e, err
		}
		if v, ok := strings.CutPrefix(line, "data:"); ok {
			lines = append(lines, strings.TrimPrefix(v, " "))
		}
	}
	if err := s.scan.Err(); err != nil {
		return e, err
	}
	if len(lines) > 0 {
		return e, io.ErrUnexpectedEOF
	}
	return e, io.EOF
}
