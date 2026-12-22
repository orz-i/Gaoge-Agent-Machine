package machine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOperationWorkerTokenDoesNotBreakDedupe(t *testing.T) {
	workspace, stateDir := t.TempDir(), filepath.Join(t.TempDir(), "state")
	worker, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	store, err := OpenOperations(OperationConfig{Workspace: workspace, StateDir: stateDir, WorkerPath: worker})
	if err != nil {
		t.Fatal(err)
	}
	req, err := normalizeOperation(OperationRequest{Commands: []Command{{Args: []string{"not-executed"}}}})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		id    string
		token string
		write func(string, operationRecord) error
	}{
		{
			id: "legacy",
			write: func(file string, record operationRecord) error {
				// Pre-token records did not serialize a worker_token field.
				legacy := struct {
					Request     OperationRequest `json:"request"`
					Workspace   string           `json:"workspace"`
					WorkspaceID string           `json:"workspace_id"`
					MachineID   string           `json:"machine_id"`
					Generation  string           `json:"generation"`
				}{record.Request, record.Workspace, record.WorkspaceID, record.MachineID, record.Generation}
				return writeJSON(file, legacy)
			},
		},
		{
			id:    "tokened",
			token: "persisted-reservation-token",
			write: func(file string, record operationRecord) error {
				record.WorkerToken = "persisted-reservation-token"
				return writeJSON(file, record)
			},
		},
	}
	for _, test := range tests {
		t.Run(test.id, func(t *testing.T) {
			record := operationRecord{Request: req, Workspace: store.workspace, WorkspaceID: store.workspaceID, MachineID: store.machineID, Generation: store.generation}
			dir, err := store.dir(test.id)
			if err != nil {
				t.Fatal(err)
			}
			if err = os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err = test.write(filepath.Join(dir, "request.json"), record); err != nil {
				t.Fatal(err)
			}
			receipt := OperationReceipt{ID: test.id, MachineID: store.machineID, Generation: store.generation, State: OperationSucceeded, AcceptedAt: time.Now().UTC()}
			if err = writeJSON(filepath.Join(dir, "receipt.json"), receipt); err != nil {
				t.Fatal(err)
			}
			// Ensure the fixtures really contain either an omitted legacy token
			// or a stored reservation token before checking Query and Submit.
			var saved map[string]json.RawMessage
			data, err := os.ReadFile(filepath.Join(dir, "request.json"))
			if err != nil {
				t.Fatalf("read fixture: %v", err)
			}
			if err = json.Unmarshal(data, &saved); err != nil {
				t.Fatalf("decode fixture: %v", err)
			}
			_, hasToken := saved["worker_token"]
			if hasToken != (test.token != "") {
				t.Fatalf("worker token presence = %v, want %v", hasToken, test.token != "")
			}
			if got, err := store.Query(test.id); err != nil || got.State != OperationSucceeded {
				t.Fatalf("Query: %+v %v", got, err)
			}
			got, err := store.Submit(context.Background(), test.id, OperationRequest{Commands: []Command{{Args: []string{"not-executed"}}}})
			if err != nil || got.State != OperationSucceeded {
				t.Fatalf("duplicate Submit: %+v %v", got, err)
			}
		})
	}
}
