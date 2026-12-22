package machine

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"testing/iotest"
)

func TestWindowsReadFileSharedBoundaries(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "request.json")
	for _, size := range []int{0, 511, 512, 513, 1<<20 + 1} {
		want := bytes.Repeat([]byte("0123456789"), size/10+1)[:size]
		if err := os.WriteFile(file, want, 0o600); err != nil {
			t.Fatal(err)
		}
		got, err := readFileShared(file)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("record of %d bytes: got %d bytes, %v", size, len(got), err)
		}
	}
}

func TestWindowsReadSharedContentsSizeHint(t *testing.T) {
	t.Parallel()
	data := bytes.Repeat([]byte("record\n"), 1024)
	prefix, tail := data[:512:512], data[512:]
	for _, hint := range []uint32{0, 1024, uint32(len(data)), 1 << 16, ^uint32(0)} {
		got, err := readSharedRemainder(iotest.HalfReader(bytes.NewReader(tail)), prefix, hint)
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("size hint %d: got %d bytes, %v", hint, len(got), err)
		}
	}
	// An error after the hinted length must still reach the caller.
	wantErr := errors.New("failed to read record")
	r := io.MultiReader(bytes.NewReader(tail), iotest.ErrReader(wantErr))
	got, err := readSharedRemainder(r, prefix, uint32(len(data)))
	if !errors.Is(err, wantErr) || !bytes.Equal(got, data) {
		t.Fatalf("read failure: got %d bytes, %v", len(got), err)
	}
}

// Measure the shared handle open, complete read and close on the same JSON
// records read by readJSON. Exclude encoding and decoding from the timings.
func BenchmarkWindowsReadFileShared(b *testing.B) {
	for _, tc := range []struct {
		name  string
		input int
	}{
		{"Receipt", 0},
		{"Stdin4KiB", 4 << 10},
		{"Stdin1MiB", 1 << 20},
		{"Stdin8MiB", MaxOperationInput},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var record any = OperationReceipt{ID: "op", State: OperationSucceeded}
			if tc.input > 0 {
				record = operationRecord{Request: OperationRequest{
					Commands: []Command{{Args: []string{"cat"}}},
					Input:    bytes.Repeat([]byte{'x'}, tc.input),
				}}
			}
			data, err := json.Marshal(record)
			if err != nil {
				b.Fatal(err)
			}
			data = append(data, '\n')
			file := filepath.Join(b.TempDir(), "record.json")
			if err := os.WriteFile(file, data, 0o600); err != nil {
				b.Fatal(err)
			}
			b.SetBytes(int64(len(data)))
			b.ReportAllocs()
			for b.Loop() {
				got, err := readFileShared(file)
				if err != nil || len(got) != len(data) || got[len(got)-1] != '\n' {
					b.Fatalf("readFileShared: %d bytes, %v", len(got), err)
				}
			}
		})
	}
}
