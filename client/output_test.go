package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// Model a response body after net/http has removed the chunk framing.
type outputStream struct{ io.Reader }

func (s outputStream) Read(p []byte) (int, error) {
	return s.Reader.Read(p[:min(len(p), 16<<10)])
}

func readTestOutput(t *testing.T, status int, body io.ReadCloser) (v1.OutputChunk, error) {
	t.Helper()
	c := &Client{base: "http://127.0.0.1", token: "token", http: &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: status, ContentLength: -1, TransferEncoding: []string{"chunked"}, Body: body}, nil
	})}}
	return c.ReadOutput(t.Context(), "local", "op", "stdout", 0, 1<<20)
}

// A further read would block on a server that has not closed the stream.
type openOutputTail struct{ t *testing.T }

func (tail openOutputTail) Read([]byte) (int, error) {
	tail.t.Fatal("read past the first complete JSON value")
	return 0, io.EOF
}

func TestReadOutputFirstValue(t *testing.T) {
	const value = `{"data":"YWJj","next_offset":3,"complete":true}`
	for _, tc := range []struct {
		name string
		body io.Reader
	}{
		{"complete without EOF", strings.NewReader(value)},
		{"second value", strings.NewReader(value + `{"data":"eHl6"}`)},
		{"trailing junk", strings.NewReader(value + `!`)},
		{"split after data", io.MultiReader(strings.NewReader(`{"data":"YWJj"`), strings.NewReader(`,"next_offset":3,"complete":true}`))},
		{"unknown fields and escapes", iotest.OneByteReader(strings.NewReader(` {"extra":{"x":"}"},"complete":true,"data":"\u0059WJj","next_offset":3}`))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := &responseBody{Reader: io.MultiReader(tc.body, openOutputTail{t})}
			got, err := readTestOutput(t, http.StatusOK, body)
			if err != nil || !body.closed || string(got.Data) != "abc" || got.NextOffset != 3 || !got.Complete {
				t.Fatalf("chunk = %+v, closed = %v, err = %v", got, body.closed, err)
			}
		})
	}
}

func TestReadOutputRetainsData(t *testing.T) {
	read := func(c byte) []byte {
		data := bytes.Repeat([]byte{c}, 32<<10)
		wire, err := json.Marshal(v1.OutputChunk{Data: data})
		if err != nil {
			t.Fatal(err)
		}
		body := io.NopCloser(outputStream{io.MultiReader(bytes.NewReader(wire), openOutputTail{t})})
		got, err := readTestOutput(t, http.StatusOK, body)
		if err != nil || !bytes.Equal(got.Data, data) {
			t.Fatalf("read %d bytes, err = %v", len(got.Data), err)
		}
		return got.Data
	}
	first := read('a')
	clear(read('b'))
	if !bytes.Equal(first, bytes.Repeat([]byte{'a'}, 32<<10)) {
		t.Fatal("second read modified the first chunk")
	}
}

func TestReadOutputErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		body io.Reader
		want error
	}{
		{"empty", strings.NewReader(""), io.EOF},
		{"truncated", strings.NewReader(`{"data":"YWJj`), io.ErrUnexpectedEOF},
		{"canceled with data", iotest.DataErrReader(io.MultiReader(strings.NewReader(`{"data":"YWJj`), iotest.ErrReader(context.Canceled))), context.Canceled},
		{"over limit", strings.NewReader(`{"data":"` + strings.Repeat("A", maxJSONResponseBytes) + `"}`), io.ErrUnexpectedEOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := &responseBody{Reader: tc.body, closeErr: io.ErrClosedPipe}
			_, err := readTestOutput(t, http.StatusOK, body)
			if !errors.Is(err, tc.want) || !errors.Is(err, io.ErrClosedPipe) {
				t.Fatalf("expected %v and close error, got %v", tc.want, err)
			}
		})
	}
	body := &responseBody{Reader: strings.NewReader(`{"code":"denied"}`), closeErr: io.ErrClosedPipe}
	_, err := readTestOutput(t, http.StatusForbidden, body)
	var apiErr *APIError
	if !body.closed || !errors.As(err, &apiErr) || apiErr.Status != http.StatusForbidden || apiErr.Detail.Code != "denied" || errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("unexpected HTTP error, closed = %v, err = %v", body.closed, err)
	}
}

func BenchmarkReadOutput(b *testing.B) {
	for _, tc := range []struct {
		name        string
		size, limit int
		chunked     bool
	}{
		{"ChunkedEmpty", 0, 1 << 20, true},
		{"Chunked64B", 64, 1 << 20, true},
		{"Chunked32KiB", 32 << 10, 32 << 10, true},
		{"Chunked1MiB", 1 << 20, 1 << 20, true},
		{"Known1MiB", 1 << 20, 1 << 20, false},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var wire bytes.Buffer
			want := v1.OutputChunk{Data: bytes.Repeat([]byte{0xff}, tc.size), NextOffset: int64(tc.size), Complete: true}
			if err := json.NewEncoder(&wire).Encode(want); err != nil {
				b.Fatal(err)
			}
			c := &Client{base: "http://127.0.0.1", token: "token", http: &http.Client{Transport: roundTripperFunc(func(*http.Request) (*http.Response, error) {
				resp := &http.Response{StatusCode: http.StatusOK, ContentLength: int64(wire.Len()), Body: io.NopCloser(outputStream{bytes.NewReader(wire.Bytes())})}
				if tc.chunked {
					resp.ContentLength = -1
					resp.TransferEncoding = []string{"chunked"}
				}
				return resp, nil
			})}}
			ctx := b.Context()
			b.SetBytes(int64(tc.size))
			b.ReportAllocs()
			for b.Loop() {
				got, err := c.ReadOutput(ctx, "local", "op", "stdout", 0, tc.limit)
				if err != nil || len(got.Data) != tc.size || got.NextOffset != want.NextOffset || !got.Complete {
					b.Fatalf("read %d bytes, offset=%d, complete=%t, err=%v", len(got.Data), got.NextOffset, got.Complete, err)
				}
			}
		})
	}
}
