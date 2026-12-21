package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// Exercise the actual gamAPI adapter/client, including URL escaping, auth,
// streaming transfers, server error receipts and SSE reconnect cursors.
func TestWorkflowAdapterAuthenticatedRoutesAndStreamRecovery(t *testing.T) {
	const mid, id, remote = "local", "workbench-fixed", "目录/a %+.txt"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer adapter-secret" {
			t.Error("missing authenticated client")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "POST /v1/machines":
			var req v1.CreateMachine
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Image != "allowed" || req.Workspace != "workspace" {
				t.Errorf("create=%+v %v", req, err)
			}
			writeFixture(t, w, `{"id":"created"}`)
		case "POST /v1/machines/local/start", "POST /v1/machines/local/stop", "DELETE /v1/machines/local":
			w.WriteHeader(http.StatusNoContent)
		case "GET /v1/workspaces":
			writeFixture(t, w, `[{"id":"workspace"}]`)
		case "POST /v1/workspaces":
			writeFixture(t, w, `{"id":"workspace"}`)
		case "DELETE /v1/workspaces/workspace":
			w.WriteHeader(http.StatusNoContent)
		case "GET /v1/machines/local/files":
			if r.URL.Query().Get("path") != "目录" {
				t.Errorf("list query=%s", r.URL.RawQuery)
			}
			writeFixture(t, w, `[{"name":"a %+.txt","size":7}]`)
		case "POST /v1/machines/local/directories", "DELETE /v1/machines/local/file":
			if r.URL.Query().Get("path") != remote {
				t.Errorf("path=%q", r.URL.Query().Get("path"))
			}
			w.WriteHeader(204)
		case "PUT /v1/machines/local/file":
			b, readErr := io.ReadAll(r.Body)
			if readErr != nil {
				t.Error(readErr)
				return
			}
			if string(b) != "payload" || r.URL.Query().Get("path") != remote {
				t.Errorf("upload=%q %s", b, r.URL.RawQuery)
			}
			writeFixture(t, w, `{"bytes":7}`)
		case "GET /v1/machines/local/file":
			if r.URL.Query().Get("path") != remote {
				t.Error("download path escaped incorrectly")
			}
			writeFixture(t, w, "payload")
		case "POST /v1/machines/local/files/search":
			writeFixture(t, w, `{"matches":[{"path":"a","line":2,"text":"match"}],"truncated":true}`)
		case "POST /v1/machines/local/files/patch":
			writeFixture(t, w, `{"path":"a","replacements":1,"bytes":4}`)
		case "PUT /v1/machines/local/operations/workbench-fixed", "GET /v1/machines/local/operations/workbench-fixed":
			writeFixture(t, w, `{"id":"workbench-fixed","state":"running"}`)
		case "POST /v1/machines/local/operations/workbench-fixed/cancel":
			w.WriteHeader(409)
			writeFixture(t, w, `{"code":"outcome_unknown","message":"private server prose","receipt":{"id":"workbench-fixed","state":"unknown"}}`)
		case "GET /v1/machines/local/operations/workbench-fixed/output":
			if r.URL.Query().Get("stream") != "stderr" || r.URL.Query().Get("offset") != "7" || r.URL.Query().Get("limit") != "32768" {
				t.Error("output cursor/range lost")
			}
			writeFixture(t, w, `{"data":"eA==","next_offset":8,"complete":false}`)
		case "GET /v1/machines/local/operations/workbench-fixed/events":
			if r.URL.Query().Get("stdout_offset") != "3" || r.URL.Query().Get("stderr_offset") != "8" {
				t.Error("SSE cursors lost")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			writeFixture(t, w, "data: {\"stream\":\"stdout\",\"chunk\":{\"data\":\"eQ==\",\"next_offset\":4}}\n\n")
		default:
			t.Errorf("unexpected route %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	p, err := NewProfile("adapter", server.URL, "adapter-secret")
	if err != nil {
		t.Fatal(err)
	}
	a, err := NewGAM(p)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	provider, ok := a.(workflowProvider)
	if !ok {
		t.Fatal("GAM adapter lacks workflows")
	}
	api := provider.Workflows()
	ctx := context.Background()
	if m, e := api.CreateMachine(ctx, v1.CreateMachine{Image: "allowed", Workspace: "workspace"}); e != nil || m.ID != "created" {
		t.Fatalf("create %v %v", m, e)
	}
	for _, call := range []func(context.Context, string) error{api.StartMachine, api.StopMachine, api.RemoveMachine} {
		if err := call(ctx, mid); err != nil {
			t.Fatal(err)
		}
	}
	if r, e := api.ListWorkspaces(ctx); e != nil || len(r) != 1 {
		t.Fatalf("list %v %v", r, e)
	}
	if r, e := api.CreateWorkspace(ctx); e != nil || r.ID != "workspace" {
		t.Fatalf("create workspace %v %v", r, e)
	}
	if e := api.RemoveWorkspace(ctx, "workspace"); e != nil {
		t.Fatal(e)
	}
	if r, e := api.List(ctx, mid, "目录"); e != nil || len(r) != 1 {
		t.Fatalf("files %v %v", r, e)
	}
	if e := api.MkdirAll(ctx, mid, remote); e != nil {
		t.Fatal(e)
	}
	if e := api.RemoveFile(ctx, mid, remote); e != nil {
		t.Fatal(e)
	}
	if n, e := api.Upload(ctx, mid, remote, strings.NewReader("payload")); e != nil || n != 7 {
		t.Fatalf("upload %d %v", n, e)
	}
	var dst strings.Builder
	if n, e := api.Download(ctx, mid, remote, &dst); e != nil || n != 7 || dst.String() != "payload" {
		t.Fatalf("download %d %v", n, e)
	}
	if r, e := api.SearchFiles(ctx, mid, v1.SearchFilesRequest{Query: "match", MaxResults: 100}); e != nil || !r.Truncated {
		t.Fatalf("search %v %v", r, e)
	}
	if r, e := api.PatchFile(ctx, mid, v1.PatchFileRequest{Path: "a", OldText: "a", NewText: "b"}); e != nil || r.Replacements != 1 {
		t.Fatalf("patch %v %v", r, e)
	}
	if r, e := api.SubmitOperation(ctx, mid, id, v1.OperationRequest{Commands: []v1.Command{{Args: []string{"program"}}}}); e != nil || r.ID != id {
		t.Fatalf("submit %v %v", r, e)
	}
	if r, e := api.QueryOperation(ctx, mid, id); e != nil || r.State != v1.OperationRunning {
		t.Fatalf("query %v %v", r, e)
	}
	if r, e := api.CancelOperation(ctx, mid, id); e == nil || r.State != v1.OperationUnknown {
		t.Fatalf("cancel receipt %v %v", r, e)
	}
	if r, e := api.ReadOutput(ctx, mid, id, "stderr", 7, 32<<10); e != nil || r.NextOffset != 8 {
		t.Fatalf("output %v %v", r, e)
	}
	stream, err := api.Events(ctx, mid, id, 3, 8)
	if err != nil {
		t.Fatal(err)
	}
	defer closeFixture(t, stream)
	if r, e := stream.Next(); e != nil || r.Chunk == nil || r.Chunk.NextOffset != 4 {
		t.Fatalf("event %v %v", r, e)
	}
}
