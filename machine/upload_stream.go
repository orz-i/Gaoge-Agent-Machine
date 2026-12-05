package machine

import (
	"io"
	"strconv"
)

// uploadStreamReader uses HTTP chunk framing on the guest stdin transport.
// Only a clean source EOF emits the terminating chunk. A failed or truncated
// transport therefore cannot look like a successful upload to the guest.
type uploadStreamReader struct {
	src     io.Reader
	buf     [32 << 10]byte
	pending []byte
	err     error
}

func (r *uploadStreamReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if len(r.pending) == 0 {
		if r.err != nil {
			return 0, r.err
		}
		n, err := r.src.Read(r.buf[:])
		r.err = err
		if n > 0 {
			r.pending = strconv.AppendInt(r.pending[:0], int64(n), 16)
			r.pending = append(r.pending, '\r', '\n')
			r.pending = append(r.pending, r.buf[:n]...)
			r.pending = append(r.pending, '\r', '\n')
		}
		if err == io.EOF {
			r.pending = append(r.pending, "0\r\n\r\n"...)
		}
		if len(r.pending) == 0 {
			return 0, err
		}
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	return n, nil
}
