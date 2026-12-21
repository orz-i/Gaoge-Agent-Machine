package machine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestQueryWithOutputAcrossExit(t *testing.T) {
	s := &Operations{root: t.TempDir(), machineID: "local"}
	dir, err := s.dir("op")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := lockFile(workerLockFile(s.root, "op"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lock.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := writeJSON(filepath.Join(dir, "request.json"), operationRecord{MachineID: "local", Request: OperationRequest{Commands: []Command{{Args: []string{"echo", "ok"}}}}}); err != nil {
		t.Fatal(err)
	}
	write := func(state OperationState, stdout, stderr string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "stdout"), []byte(stdout), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "stderr"), []byte(stderr), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := writeJSON(filepath.Join(dir, "receipt.json"), OperationReceipt{ID: "op", State: state}); err != nil {
			t.Fatal(err)
		}
	}
	write(OperationRunning, "abcd", "01xy")
	r, out, diag, err := s.QueryWithOutput(t.Context(), "op", 1, 2, 2)
	if err != nil || r.State != OperationRunning || string(out.Data) != "bc" || out.NextOffset != 3 || out.Complete ||
		string(diag.Data) != "xy" || diag.NextOffset != 4 || diag.Complete {
		t.Fatalf("running read: %v %+v %+v %v", r.State, out, diag, err)
	}
	write(OperationFailed, "abcde", "01xyz")
	r, out, diag, err = s.QueryWithOutput(t.Context(), "op", out.NextOffset, diag.NextOffset, 2)
	if err != nil || r.State != OperationFailed || string(out.Data) != "de" || out.NextOffset != 5 || !out.Complete ||
		string(diag.Data) != "z" || diag.NextOffset != 5 || !diag.Complete {
		t.Fatalf("terminal read: %v %+v %+v %v", r.State, out, diag, err)
	}
}

func TestQueryWithOutputRejectsInvalidReads(t *testing.T) {
	s := &Operations{root: t.TempDir()}
	for _, tc := range []struct {
		stdout, stderr int64
		limit          int
	}{
		{-1, 0, 1}, {0, -1, 1}, {0, 0, 0}, {0, 0, MaxOutputChunk + 1},
	} {
		if _, _, _, err := s.QueryWithOutput(t.Context(), "op", tc.stdout, tc.stderr, tc.limit); err == nil || err.Error() != "invalid output range" {
			t.Errorf("range %+v: %v", tc, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, _, err := s.QueryWithOutput(ctx, "op", 0, 0, MaxOutputChunk); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled read: %v", err)
	}
}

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
