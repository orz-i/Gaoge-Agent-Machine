package machine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Windows file names are case-insensitive and reserve DOS device names;
// operation IDs are neither.

func TestWindowsOperationIDsDifferingInCase(t *testing.T) {
	store, _ := openTestOperations(t)
	ctx := context.Background()
	ids := []string{"build", "BUILD", "Build", "bUILD"}
	for _, id := range ids {
		req := OperationRequest{Commands: []Command{{Args: []string{"cmd.exe", "/c", "echo " + id}}}}
		if r, err := store.Submit(ctx, id, req); err != nil || r.ID != id || r.State != OperationAccepted {
			t.Fatalf("submit %s: %+v %v", id, r, err)
		}
	}
	// Each ID ran once, in its own reservation.
	for _, id := range ids {
		r := waitReceipt(t, func() (OperationReceipt, error) { return store.Query(id) }, OperationReceipt.Terminal)
		if r.ID != id || r.State != OperationSucceeded {
			t.Fatalf("query %s: %+v", id, r)
		}
		waitWorkerReleased(t, store, id)
		out, err := store.ReadOutput(id, "stdout", 0, 64)
		if err != nil || string(out.Data) != id+"\r\n" || !out.Complete {
			t.Fatalf("output %s: %q %+v %v", id, out.Data, out, err)
		}
	}
	// A repeat of one ID deduplicates to that ID, not to a case variant.
	req := OperationRequest{Commands: []Command{{Args: []string{"cmd.exe", "/c", "echo Build"}}}}
	if r, err := store.Submit(ctx, "Build", req); err != nil || r.ID != "Build" || r.State != OperationSucceeded {
		t.Fatalf("dedupe: %+v %v", r, err)
	}
	if _, err := store.Submit(ctx, "Build", OperationRequest{Commands: []Command{{Args: []string{"cmd.exe", "/c", "exit 1"}}}}); !errors.Is(err, ErrOperationConflict) {
		t.Fatalf("conflict: %v", err)
	}
	if _, err := store.Query("bUiLd"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unsubmitted case variant: %v", err)
	}
}

func TestWindowsOperationDirName(t *testing.T) {
	long := strings.Repeat("A", 128)
	for id, want := range map[string]string{
		"job1":   "job1",
		"a_b-9":  "a_b-9",
		"Job1":   "job1.1",
		"jOB1":   "job1.6",
		"BUILD":  "build.f1",
		"buildX": "buildx.02",
		long:     strings.ToLower(long) + "." + strings.Repeat("f", 32),
	} {
		if got := operationDirName(id); got != want {
			t.Errorf("operationDirName(%q) = %q, want %q", id, got, want)
		}
	}
	// Names are distinct even after case folding, and never a lock file name.
	seen := map[string]string{}
	for _, id := range []string{"ab", "Ab", "aB", "AB", "ab1", "Ab1", "a", "A", "lock", "LOCK", "x0", "X0"} {
		name := strings.ToLower(operationDirName(id))
		if other, ok := seen[name]; ok {
			t.Fatalf("%q and %q share %q", id, other, name)
		}
		seen[name] = id
		if strings.HasSuffix(name, ".lock") || !filepath.IsLocal(name) {
			t.Fatalf("%q maps to %q", id, name)
		}
	}
	if n := len(operationDirName(long)) + len(".lock"); n > 255 {
		t.Fatalf("name of %d characters", n)
	}
}

func TestWindowsReservedDeviceOperationID(t *testing.T) {
	store, _ := openTestOperations(t)
	req := OperationRequest{Commands: []Command{{Args: []string{"cmd.exe", "/c", "echo device> device"}}}}
	for _, id := range []string{"NUL", "nul", "Con", "PRN", "aux", "COM1", "com9", "LPT1", "lpt9"} {
		if r, err := store.Submit(context.Background(), id, req); !errors.Is(err, ErrInvalidOperationID) || r.State != "" {
			t.Fatalf("submit %s: %+v %v", id, r, err)
		}
		if _, err := store.Query(id); !errors.Is(err, ErrInvalidOperationID) {
			t.Fatalf("query %s: %v", id, err)
		}
	}
	if _, err := os.Stat(filepath.Join(store.workspace, "device")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("device ID ran: %v", err)
	}
	// Names that only start like a device name are ordinary IDs.
	for _, id := range []string{"NULL", "con-1", "COM10", "lpt", "aux_"} {
		if _, err := store.Query(id); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("query %s: %v", id, err)
		}
	}
}
