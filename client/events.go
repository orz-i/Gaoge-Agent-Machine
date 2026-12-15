package client

import (
	"bufio"
	"bytes"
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
	data *bytes.Buffer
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
	return &EventStream{body: resp.Body, scan: scan, data: new(bytes.Buffer)}, nil
}

func (s *EventStream) Close() error { return s.body.Close() }

func (s *EventStream) Next() (v1.OutputEvent, error) {
	var e v1.OutputEvent
	data := s.data
	defer func() {
		// Reuse space for ordinary chunks without retaining a large receipt.
		if data.Cap() > 64<<10 {
			*data = bytes.Buffer{}
		} else {
			data.Reset()
		}
	}()
	haveData := false // An empty data: line still counts.
	for s.scan.Scan() {
		line := s.scan.Bytes()
		if len(line) == 0 {
			if !haveData {
				continue
			}
			err := json.Unmarshal(data.Bytes(), &e)
			return e, err
		}
		if v, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			if haveData {
				data.WriteByte('\n')
			}
			// Copy the payload before the next Scan invalidates line.
			data.Write(bytes.TrimPrefix(v, []byte(" ")))
			haveData = true
		}
	}
	if err := s.scan.Err(); err != nil {
		return e, err
	}
	if haveData {
		return e, io.ErrUnexpectedEOF
	}
	return e, io.EOF
}
