package machine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Windows file names are case-insensitive and reserve DOS device names;
// operation IDs are neither.

func TestWindowsReservedDeviceOperationID(t *testing.T) {
	store, _ := openTestOperations(t)
	req := OperationRequest{Command: Command{Args: []string{"cmd.exe", "/c", "echo device> device"}}}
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
