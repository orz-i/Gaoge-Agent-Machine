package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

func TestCodingFileHTTPClient(t *testing.T) {
	t.Parallel()
	s := newLocalTestServer(t)
	httpServer := httptest.NewServer(s)
	defer httpServer.Close()
	c, err := client.New(httpServer.URL, strings.Repeat("t", 32))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx := context.Background()
	if _, err := c.Upload(ctx, "local", "file.go", strings.NewReader("Old\nold old\n")); err != nil {
		t.Fatal(err)
	}
	search, err := c.SearchFiles(ctx, "local", v1.SearchFilesRequest{Query: "OLD", IgnoreCase: true, Glob: "*.go"})
	if err != nil || len(search.Matches) != 2 || search.Truncated || search.Matches[1].Line != 2 {
		t.Fatalf("search: %+v, %v", search, err)
	}
	search, err = c.SearchFiles(ctx, "local", v1.SearchFilesRequest{Query: "absent"})
	if err != nil || search.Matches == nil || len(search.Matches) != 0 {
		t.Fatalf("empty search: %+v, %v", search, err)
	}
	search, err = c.SearchFiles(ctx, "local", v1.SearchFilesRequest{Query: "^old$", Regex: true, WholeWord: true, IgnoreCase: true, ContextLines: 1})
	if err != nil || len(search.Matches) != 1 || search.Matches[0].Text != "Old" || len(search.Matches[0].After) != 1 || search.Matches[0].After[0] != "old old" {
		t.Fatalf("extended search: %+v, %v", search, err)
	}
	for _, tc := range []struct {
		name, route string
		req         any
		status      int
		code        string
		message     string
	}{
		{"invalid query", "search", v1.SearchFilesRequest{}, 400, "invalid_request", ""},
		{"search traversal", "search", v1.SearchFilesRequest{Query: "old", Path: "../"}, 400, "invalid_path", ""},
		{"invalid glob", "search", v1.SearchFilesRequest{Query: "old", Glob: "["}, 400, "invalid_request", ""},
		{"invalid regex", "search", v1.SearchFilesRequest{Query: "[", Regex: true}, 400, "invalid_request", ""},
		{"invalid context", "search", v1.SearchFilesRequest{Query: "old", ContextLines: 6}, 400, "invalid_request", ""},
		{"ambiguous", "patch", v1.PatchFileRequest{Path: "file.go", OldText: "old", NewText: "new"}, 409, "conflict", "old_text is ambiguous; provide more context or set replace_all"},
		{"missing old", "patch", v1.PatchFileRequest{Path: "file.go", OldText: "absent"}, 409, "conflict", "old_text not found"},
		{"missing file", "patch", v1.PatchFileRequest{Path: "missing", OldText: "old"}, 404, "not_found", ""},
		{"empty old", "patch", v1.PatchFileRequest{Path: "file.go"}, 400, "invalid_request", ""},
		{"patch traversal", "patch", v1.PatchFileRequest{Path: "../file.go", OldText: "old"}, 400, "invalid_path", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := json.Marshal(tc.req)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", "/v1/machines/local/files/"+tc.route, bytes.NewReader(data))
			req.Header.Set("Authorization", "Bearer "+strings.Repeat("t", 32))
			w := httptest.NewRecorder()
			s.ServeHTTP(w, req)
			var detail v1.Error
			if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil || w.Code != tc.status || detail.Code != tc.code || (tc.message != "" && detail.Message != tc.message) {
				t.Fatalf("HTTP %d: %s, %v", w.Code, w.Body.String(), err)
			}
		})
	}
	patch, err := c.PatchFile(ctx, "local", v1.PatchFileRequest{Path: "file.go", OldText: "old", NewText: "new", ReplaceAll: true})
	if err != nil || patch.Replacements != 2 || patch.Bytes != 12 || patch.Path != "file.go" {
		t.Fatalf("patch: %+v, %v", patch, err)
	}
	var content bytes.Buffer
	if _, err := c.Download(ctx, "local", "file.go", &content); err != nil || content.String() != "Old\nnew new\n" {
		t.Fatalf("patched content: %q, %v", content.String(), err)
	}
	if _, err := c.PatchFile(ctx, "local", v1.PatchFileRequest{Path: "file.go", OldText: "missing"}); err == nil {
		t.Fatal("client lost conflict")
	} else {
		var apiErr *client.APIError
		if !errors.As(err, &apiErr) || apiErr.Status != 409 || apiErr.Detail.Code != "conflict" {
			t.Fatalf("client error: %v", err)
		}
	}
	for _, tc := range []struct {
		name, data string
		status     int
		code       string
	}{
		{"binary", "old\x00", 400, "invalid_request"},
		{"large", "old" + strings.Repeat("x", machine.MaxPatchFileBytes), 413, "too_large"},
	} {
		if err := os.WriteFile(filepath.Join(s.local.Info().Workspace, tc.name), []byte(tc.data), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := c.PatchFile(ctx, "local", v1.PatchFileRequest{Path: tc.name, OldText: "old", NewText: "new"})
		var apiErr *client.APIError
		if !errors.As(err, &apiErr) || apiErr.Status != tc.status || apiErr.Detail.Code != tc.code {
			t.Fatalf("%s: %v", tc.name, err)
		}
	}
}

type codingContainerBackend struct {
	machine.ContainerBackend
	backend string
	local   *machine.Local
}

func (b *codingContainerBackend) Close() error { return nil }

func (b *codingContainerBackend) Inspect(_ context.Context, id string) (machine.ContainerInfo, error) {
	return machine.ContainerInfo{Info: machine.Info{ID: id, Backend: b.backend, State: machine.Running}}, nil
}

func (b *codingContainerBackend) SearchFiles(ctx context.Context, _ string, req machine.SearchFilesRequest) (machine.SearchFilesResponse, error) {
	return b.local.SearchFiles(ctx, req)
}

func (b *codingContainerBackend) PatchFile(ctx context.Context, _ string, req machine.PatchFileRequest) (machine.PatchFileResponse, error) {
	return b.local.PatchFile(ctx, req)
}

func TestCodingFileContainerRoutes(t *testing.T) {
	t.Parallel()
	for _, backend := range []string{"docker", "wslc"} {
		t.Run(backend, func(t *testing.T) {
			s := newLocalTestServer(t)
			s.docker = &codingContainerBackend{backend: backend, local: s.local}
			if _, err := s.local.Upload("file", strings.NewReader("old")); err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct{ route, body string }{{"search", `{"query":"old"}`}, {"patch", `{"path":"file","old_text":"old","new_text":"new"}`}} {
				r := httptest.NewRequest("POST", "/v1/machines/"+strings.Repeat("a", 64)+"/files/"+tc.route, strings.NewReader(tc.body))
				r.Header.Set("Authorization", "Bearer "+strings.Repeat("t", 32))
				w := httptest.NewRecorder()
				s.ServeHTTP(w, r)
				if w.Code != http.StatusOK {
					t.Fatalf("%s %s: %d %s", backend, tc.route, w.Code, w.Body.String())
				}
			}
		})
	}
}
