package machine

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadOperationOutputGrowth(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stdout")
	missing, err := readOperationOutput(path, 0, MaxOutputChunk, false)
	if err != nil || missing.Data != nil || missing.NextOffset != 0 || missing.Complete {
		t.Fatalf("missing output: %+v, %v", missing, err)
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	}()

	var offset int64
	poll := func(added string, terminal bool) {
		t.Helper()
		if _, err := f.WriteString(added); err != nil {
			t.Fatal(err)
		}
		chunk, err := readOperationOutput(path, offset, MaxOutputChunk, terminal)
		if err != nil || chunk.Data == nil || string(chunk.Data) != added || cap(chunk.Data) != len(added) ||
			chunk.NextOffset != offset+int64(len(added)) || chunk.Complete != terminal {
			t.Fatalf("poll at %d: %+v, cap=%d, %v", offset, chunk, cap(chunk.Data), err)
		}
		offset = chunk.NextOffset
	}
	poll("", false)
	poll("abc", false)
	poll("", false)
	poll("de", true)
}

func TestReadOperationOutputDirectory(t *testing.T) {
	dir := t.TempDir()
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := readOperationOutput(dir, info.Size(), 1, false); err == nil {
		t.Fatal("expected a directory read error")
	}
}

func BenchmarkReadOperationOutput(b *testing.B) {
	const size = 32 << 10
	path := filepath.Join(b.TempDir(), "stdout")
	if err := os.WriteFile(path, make([]byte, size), 0o600); err != nil {
		b.Fatal(err)
	}
	for _, tc := range []struct {
		name             string
		remaining, limit int
	}{
		{"Idle32K", 0, size},
		{"Tail32K", 8, size},
		{"Idle1M", 0, MaxOutputChunk},
		{"Full32K", size, size},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				chunk, err := readOperationOutput(path, int64(size-tc.remaining), tc.limit, false)
				if err != nil || len(chunk.Data) != tc.remaining {
					b.Fatalf("read %d bytes, %v", len(chunk.Data), err)
				}
			}
		})
	}
}
