package machine

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func blockOperationReceipt(t *testing.T, dir string) {
	t.Helper()
	file := filepath.Join(dir, "receipt.json")
	if err := os.Mkdir(file, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(file, "blocker"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestOperationRunningReceiptFailureDoesNotDispatch(t *testing.T) {
	workspace, dir := t.TempDir(), t.TempDir()
	blockOperationReceipt(t, dir)
	m, err := OpenLocal(workspace)
	if err != nil {
		t.Fatal(err)
	}
	defer closeOwnedTestResource(t, m)
	args := []string{"/bin/sh", "-c", "printf bad > dispatched"}
	if runtime.GOOS == "windows" {
		args = []string{"cmd.exe", "/d", "/c", "echo bad> dispatched"}
	}
	w := operationWorker{
		dir:     dir,
		record:  operationRecord{Request: OperationRequest{Commands: []Command{{Args: args}}}},
		receipt: OperationReceipt{ID: "blocked", State: OperationAccepted},
	}
	if err = w.run(m); err == nil {
		t.Fatal("running receipt publication unexpectedly succeeded")
	}
	if m.Info().State != Stopped {
		t.Fatal("failed running publication left its machine open")
	}
	if _, err = os.Stat(filepath.Join(workspace, "dispatched")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("workload ran before its running receipt was durable: %v", err)
	}
	// On Windows an open output handle would prevent this cleanup.
	for _, stream := range []string{"stdout", "stderr"} {
		if err = os.Remove(filepath.Join(dir, stream)); err != nil {
			t.Fatalf("output handle remained open after publication failure: %v", err)
		}
	}
}

func TestOperationFinishRetainsCauseWhenPersistenceFails(t *testing.T) {
	dir := t.TempDir()
	blockOperationReceipt(t, dir)
	cause := errors.New("output sync failed")
	w := operationWorker{dir: dir, receipt: OperationReceipt{ID: "blocked", State: OperationRunning}}
	err := w.finish(OperationFailed, cause)
	var publishErr *os.LinkError
	if !errors.Is(err, cause) || !errors.As(err, &publishErr) {
		t.Fatalf("lost the workload error or receipt persistence error: %v", err)
	}
}

func TestOperationJSONEncodeFailurePreservesReceipt(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "receipt.json")
	original := OperationReceipt{ID: "original", State: OperationAccepted}
	if err := writeJSON(file, original); err != nil {
		t.Fatal(err)
	}
	var encodeErr *json.UnsupportedTypeError
	if err := writeJSON(file, make(chan struct{})); !errors.As(err, &encodeErr) {
		t.Fatalf("encode error was lost: %v", err)
	}
	var got OperationReceipt
	if err := readJSON(file, &got); err != nil {
		t.Fatal(err)
	}
	if got.ID != original.ID || got.State != original.State {
		t.Fatalf("failed encoding replaced the receipt: %+v", got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "receipt.json" {
		t.Fatalf("temporary record leaked: %v %v", entries, err)
	}
}
