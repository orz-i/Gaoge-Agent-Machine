package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func TestGuestCodingCommands(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "file.go"), []byte("old old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	if err := run(context.Background(), []string{"search-files", "--workspace", dir, "--", "."}, strings.NewReader(`{"query":"old","glob":"*.go"}`), &out, &stderr); err != nil {
		t.Fatalf("guest search: %v, %s", err, stderr.String())
	}
	var search v1.SearchFilesResponse
	if err := json.Unmarshal(out.Bytes(), &search); err != nil || len(search.Matches) != 1 || search.Matches[0].Path != "file.go" {
		t.Fatalf("search response: %s, %v", out.String(), err)
	}
	out.Reset()
	err := run(context.Background(), []string{"patch-file", "--workspace", dir, "--", "file.go"}, strings.NewReader(`{"old_text":"old","new_text":"new"}`), &out, &stderr)
	var status exitStatus
	var detail v1.Error
	if !errors.As(err, &status) || status != 1 || json.Unmarshal(stderr.Bytes(), &detail) != nil || detail.Code != "conflict" || detail.Message != "old_text is ambiguous; provide more context or set replace_all" {
		t.Fatalf("guest conflict: %v, %s", err, stderr.String())
	}
	stderr.Reset()
	if err := run(context.Background(), []string{"patch-file", "--workspace", dir, "--", "file.go"}, strings.NewReader(`{"old_text":"old","new_text":"new","replace_all":true}`), &out, &stderr); err != nil {
		t.Fatalf("guest patch: %v, %s", err, stderr.String())
	}
	var patch v1.PatchFileResponse
	if err := json.Unmarshal(out.Bytes(), &patch); err != nil || patch.Replacements != 2 || patch.Bytes != 8 {
		t.Fatalf("patch response: %s, %v", out.String(), err)
	}
	if err := run(context.Background(), []string{"search-files", "--workspace", dir, "--", "."}, strings.NewReader(`{"query":"old"} {}`), io.Discard, io.Discard); err == nil {
		t.Fatal("extra JSON request accepted")
	}
}

func TestGuestPatchAllowsJSONEscapeExpansion(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	text := strings.Repeat("<", 3<<20)
	if err := os.WriteFile(filepath.Join(dir, "page.html"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(v1.PatchFileRequest{Path: "page.html", OldText: text, NewText: ""})
	if err != nil || len(data) <= 12<<20 {
		t.Fatalf("expected guest JSON to expand past the HTTP input limit: %d, %v", len(data), err)
	}
	var out, stderr bytes.Buffer
	err = run(context.Background(), []string{"patch-file", "--workspace", dir, "--", "page.html"}, bytes.NewReader(data), &out, &stderr)
	var patch v1.PatchFileResponse
	if err != nil || json.Unmarshal(out.Bytes(), &patch) != nil || patch.Replacements != 1 || patch.Bytes != 0 {
		t.Fatalf("expanded guest JSON: %+v %v %s", patch, err, stderr.String())
	}
}
