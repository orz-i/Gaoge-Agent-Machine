//go:build darwin || linux

package machine

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	// Exercise the real detached worker path without building a second CLI.
	if len(os.Args) == 6 && os.Args[1] == "operation-worker" && os.Args[2] == "--state-dir" && os.Args[4] == "--id" {
		if err := RunOperationWorker(os.Args[3], os.Args[5], os.NewFile(3, "operation-lock")); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestLocalOperations(t *testing.T) {
	ws, state := t.TempDir(), filepath.Join(t.TempDir(), "state")
	worker, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := OperationConfig{Workspace: ws, StateDir: state, WorkerPath: worker}
	store, err := OpenOperations(cfg)
	if err != nil {
		t.Fatal(err)
	}
	req := OperationRequest{Commands: []Command{{Args: []string{"/bin/sh", "-c", "printf x >> count; cat; printf error >&2; exit 7"}}}, Input: []byte("hello world")}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, e := store.Submit(ctx, "once", req); errs <- e }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	// A completely new SDK binding queries the same physical execution.
	store, err = OpenOperations(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r := waitReceipt(t, func() (OperationReceipt, error) { return store.Query("once") }, OperationReceipt.Terminal)
	if r.State != OperationFailed || r.ExitCode == nil || *r.ExitCode != 7 {
		t.Fatalf("receipt: %+v", r)
	}
	count, err := os.ReadFile(filepath.Join(ws, "count"))
	if err != nil || string(count) != "x" {
		t.Fatalf("duplicate execution: %q %v", count, err)
	}
	if again, err := store.Submit(ctx, "once", req); err != nil || again.State != r.State || !again.AcceptedAt.Equal(r.AcceptedAt) {
		t.Fatalf("duplicate: %+v %v", again, err)
	}
	if _, err = store.Submit(ctx, "once", OperationRequest{Commands: []Command{{Args: []string{"true"}}}}); !errors.Is(err, ErrOperationConflict) {
		t.Fatalf("conflict: %v", err)
	}
	first, err := store.ReadOutput("once", "stdout", 0, 5)
	if err != nil || string(first.Data) != "hello" || first.NextOffset != 5 || first.Complete {
		t.Fatalf("first: %+v %v", first, err)
	}
	last, err := store.ReadOutput("once", "stdout", first.NextOffset, 16)
	if err != nil || string(last.Data) != " world" || !last.Complete {
		t.Fatalf("last: %+v %v", last, err)
	}
	stderr, err := store.ReadOutput("once", "stderr", 0, 16)
	if err != nil || string(stderr.Data) != "error" || !stderr.Complete {
		t.Fatalf("stderr: %+v %v", stderr, err)
	}
	if _, err = store.Submit(ctx, "cancel", OperationRequest{Commands: []Command{{Args: []string{"/bin/sh", "-c", "printf ready; sleep 30; printf bad > late"}}}}); err != nil {
		t.Fatal(err)
	}
	waitReceipt(t, func() (OperationReceipt, error) {
		r, err := store.Query("cancel")
		if err != nil {
			return r, err
		}
		chunk, err := store.ReadOutput("cancel", "stdout", 0, 16)
		if err == nil && string(chunk.Data) == "ready" {
			return r, nil
		}
		r.State = OperationAccepted
		return r, err
	}, func(r OperationReceipt) bool { return r.State == OperationRunning })
	r, err = store.Cancel(ctx, "cancel")
	if err != nil || r.State != OperationCancelled || r.ExitCode == nil || *r.ExitCode != -1 {
		t.Fatalf("cancel: %+v %v", r, err)
	}
	if _, err = os.Stat(filepath.Join(ws, "late")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancelled command reached late step: %v", err)
	}
}

func TestOperationUnknownDoesNotReplay(t *testing.T) {
	ws, state := t.TempDir(), filepath.Join(t.TempDir(), "state")
	worker, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	store, err := OpenOperations(OperationConfig{Workspace: ws, StateDir: state, WorkerPath: worker})
	if err != nil {
		t.Fatal(err)
	}
	req := OperationRequest{Commands: []Command{{Args: []string{"/bin/sh", "-c", "printf bad > replayed"}, Dir: "."}}}
	dir := filepath.Join(state, "lost")
	if err = os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	record := operationRecord{Request: req, Workspace: store.workspace, WorkspaceID: store.workspaceID, MachineID: store.machineID, Generation: store.generation}
	if err = writeJSON(filepath.Join(dir, "request.json"), record); err != nil {
		t.Fatal(err)
	}
	if err = writeJSON(filepath.Join(dir, "receipt.json"), OperationReceipt{ID: "lost", MachineID: store.machineID, Generation: store.generation, State: OperationRunning}); err != nil {
		t.Fatal(err)
	}
	r, err := store.Submit(context.Background(), "lost", req)
	if err != nil || r.State != OperationUnknown {
		t.Fatalf("lost: %+v %v", r, err)
	}
	if _, err = os.Stat(filepath.Join(ws, "replayed")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unknown was replayed: %v", err)
	}
	if _, err = store.Query("../lost"); err == nil {
		t.Fatal("path escape accepted")
	}
	if _, err = OpenOperations(OperationConfig{Workspace: ws, StateDir: filepath.Join(ws, "state"), WorkerPath: worker}); err == nil {
		t.Fatal("state inside workspace accepted")
	}
}

func TestIncompletePrivateReservationDoesNotStrandID(t *testing.T) {
	ws, state := t.TempDir(), filepath.Join(t.TempDir(), "state")
	worker, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	store, err := OpenOperations(OperationConfig{Workspace: ws, StateDir: state, WorkerPath: worker})
	if err != nil {
		t.Fatal(err)
	}
	stage, err := os.MkdirTemp(state, ".reservation-")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(stage, "request.json"), []byte("incomplete"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A crash before atomic publication has no public operation identity.
	if _, err = store.Query("retry"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staged reservation exposed: %v", err)
	}
	req := OperationRequest{Commands: []Command{{Args: []string{"/bin/sh", "-c", "printf x >> count"}}}}
	if _, err = store.Submit(context.Background(), "retry", req); err != nil {
		t.Fatal(err)
	}
	r := waitReceipt(t, func() (OperationReceipt, error) { return store.Query("retry") }, OperationReceipt.Terminal)
	if r.State != OperationSucceeded {
		t.Fatalf("receipt: %+v", r)
	}
	if _, err = store.Submit(context.Background(), "retry", req); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(ws, "count"))
	if err != nil || string(data) != "x" {
		t.Fatalf("duplicate: %q %v", data, err)
	}
}

func TestOperationOutputLimit(t *testing.T) {
	var b strings.Builder
	w := &limitedOperationWriter{w: &b, left: 3}
	if n, err := io.WriteString(w, "abcdef"); err != nil || n != 6 || b.String() != "abc" || !w.truncated {
		t.Fatalf("writer: %d %q %v", n, b.String(), err)
	}
	if n, err := io.WriteString(w, "next"); err != nil || n != 4 || b.String() != "abc" {
		t.Fatalf("writer: %d %q %v", n, b.String(), err)
	}
}

func TestOperationBatchPreservesFailingSignal(t *testing.T) {
	t.Parallel()
	m, workspace := codingMachine(t, nil)
	w := operationWorker{dir: t.TempDir(), record: operationRecord{Request: OperationRequest{Commands: []Command{
		{Args: []string{"/bin/sh", "-c", "printf first"}},
		{Args: []string{"/bin/sh", "-c", "kill -TERM $$"}},
		{Args: []string{"/bin/sh", "-c", "printf bad > late"}},
	}}}, receipt: OperationReceipt{ID: "signal", State: OperationAccepted}}
	if err := w.run(m); err != nil {
		t.Fatal(err)
	}
	if w.receipt.State != OperationFailed || w.receipt.ExitCode == nil || *w.receipt.ExitCode != -1 || w.receipt.Signal != "terminated" {
		t.Fatalf("failing signal receipt: %+v", w.receipt)
	}
	if _, err := os.Stat(filepath.Join(workspace, "late")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("later command ran: %v", err)
	}
}
