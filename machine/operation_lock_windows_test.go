package machine

import (
	"context"
	"errors"
	"os"
	"testing"
)

// A worker whose operation directory was removed externally still holds its
// lock byte; a new reservation of that ID must not share the lock with it.
func TestWindowsSubmitRefusesLockOfRunningWorker(t *testing.T) {
	store, _ := openTestOperations(t)
	file := workerLockFile(store.root, "orphan")
	h, err := openLockFile(file)
	if err != nil {
		t.Fatal(err)
	}
	old := os.NewFile(uintptr(h), file)
	defer closeOwnedTestResource(t, old)
	if err = lockByte(h, workerLockByte, true); err != nil {
		t.Fatal(err)
	}
	if _, err = lockReservation(file); !errors.Is(err, errLockHeld) {
		t.Fatalf("reservation with a live worker byte: got %v, want errLockHeld", err)
	}
	req := OperationRequest{Commands: []Command{{Args: []string{"cmd.exe", "/c", "echo ran> ran"}}}}
	if r, err := store.Submit(context.Background(), "orphan", req); !errors.Is(err, errLockHeld) || r.State != "" {
		t.Fatalf("submit: %+v %v", r, err)
	}
	if _, err = store.Query("orphan"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused reservation published: %v", err)
	}
	// The refused probe left the old worker's byte held and took nothing.
	if f, err := tryLockFile(file); !errors.Is(err, errLockHeld) {
		if f != nil {
			closeOwnedTestResource(t, f)
		}
		t.Fatalf("old worker byte: %v", err)
	}
	if err = unlockByte(h, workerLockByte); err != nil {
		t.Fatal(err)
	}
	if _, err = store.Submit(context.Background(), "orphan", req); err != nil {
		t.Fatal(err)
	}
	if r := waitReceipt(t, func() (OperationReceipt, error) { return store.Query("orphan") }, OperationReceipt.Terminal); r.State != OperationSucceeded {
		t.Fatalf("receipt: %+v", r)
	}
	waitWorkerReleased(t, store, "orphan")
}
