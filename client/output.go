package client

import (
	"bytes"
	"encoding/json"
	"io"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// Retain at most one scratch buffer between calls. Unmarshal allocates the
// returned Data separately, so callers never share this storage.
var outputScratch = make(chan []byte, 1)

func decodeOutput(r io.Reader, out *v1.OutputChunk) error {
	var buf []byte
	select {
	case buf = <-outputScratch:
	default:
		buf = make([]byte, 0, 512)
	}
	defer func() {
		clear(buf)
		select {
		case outputScratch <- buf[:0]:
		default:
		}
	}()

	// Grow with the actual response, up to a base64-encoded 1 MiB chunk.
	const maxBuffer = 1536 << 10
	for {
		start := len(buf)
		n, err := r.Read(buf[start:cap(buf)])
		buf = buf[:start+n]
		if err != nil || len(buf) == maxBuffer || !insideOutputData(buf, start) {
			if bytes.IndexByte(buf[start:], '}') >= 0 && json.Unmarshal(buf, out) == nil {
				return nil
			}
			// Replay the prefix for nonstandard layouts, trailing values and
			// errors, including a read error delivered with the last bytes.
			if err != nil {
				r = outputReadError{err}
			}
			*out = v1.OutputChunk{} // Unmarshal may have set some fields.
			return json.NewDecoder(io.MultiReader(bytes.NewReader(buf), r)).Decode(out)
		}
		if len(buf) == cap(buf) {
			// The third growth fits a base64-encoded 32 KiB chunk.
			larger := make([]byte, len(buf), min(5*len(buf), maxBuffer))
			copy(larger, buf)
			buf = larger
		}
	}
}

// Only read ahead while the server's initial data string is definitely
// unfinished. A complete value must be returned without waiting for EOF.
func insideOutputData(buf []byte, start int) bool {
	const prefix = `{"data":"`
	if !bytes.HasPrefix(buf, []byte(prefix)) {
		return false
	}
	for _, c := range buf[max(start, len(prefix)):] {
		if c < ' ' || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

type outputReadError struct{ err error }

func (e outputReadError) Read([]byte) (int, error) { return 0, e.err }
