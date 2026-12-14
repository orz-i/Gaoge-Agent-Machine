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
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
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
	checkGuestCodingError(t, err, &out, &stderr, "conflict", "old_text is ambiguous; provide more context or set replace_all")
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

func checkGuestCodingError(t *testing.T, err error, stdout, stderr *bytes.Buffer, wantCode, wantMessage string) {
	t.Helper()
	// The container reads all of stderr, including any final CLI diagnostic.
	code := commandExitCode(err, stderr)
	var status exitStatus
	if !errors.As(err, &status) || status != 1 || code != 1 || stdout.Len() != 0 {
		t.Fatalf("guest error: %v, exit %d, stdout %q", err, code, stdout.String())
	}
	var detail v1.Error
	if err := json.Unmarshal(stderr.Bytes(), &detail); err != nil || detail.Code != wantCode || detail.Message != wantMessage {
		t.Fatalf("guest stderr: %q, %v", stderr.String(), err)
	}
}

func TestGuestSearchErrorOutput(t *testing.T) {
	t.Parallel()
	args := []string{"search-files", "--workspace", t.TempDir(), "--", "."}
	var out, stderr bytes.Buffer
	err := run(context.Background(), args, strings.NewReader(`{"query":""}`), &out, &stderr)
	checkGuestCodingError(t, err, &out, &stderr, "invalid_request", "query must contain 1..256 characters")

	err = run(context.Background(), args, strings.NewReader(`{"query":""}`), io.Discard, failingWriter{io.ErrClosedPipe})
	if !errors.Is(err, machine.ErrInvalidFileRequest) || !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("lost search or stderr write error: %v", err)
	}
	err = run(context.Background(), args, strings.NewReader(`{"query":"ok"}`), failingWriter{io.ErrClosedPipe}, io.Discard)
	if !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("lost stdout write error: %v", err)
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
