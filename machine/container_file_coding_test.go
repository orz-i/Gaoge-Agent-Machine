package machine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func TestSharedGuestCodingFileHelpers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	m, _ := codingMachine(t, map[string]string{"file.go": "old old"})
	run := func(ctx context.Context, id string, req Command, streams Streams) (ContainerResult, error) {
		if id != "cid" || !slices.Equal(req.Args, []string{guestCLI, req.Args[1], "--workspace", dockerWorkspacePath, "--", req.Args[len(req.Args)-1]}) {
			t.Fatalf("incorrect guest convention: %s %+v", id, req.Args)
		}
		var response any
		var err error
		switch req.Args[1] {
		case "search-files":
			var request SearchFilesRequest
			if err := json.NewDecoder(streams.Stdin).Decode(&request); err != nil {
				t.Fatal(err)
			}
			response, err = m.SearchFiles(ctx, request)
		case "patch-file":
			var request PatchFileRequest
			if err := json.NewDecoder(streams.Stdin).Decode(&request); err != nil {
				t.Fatal(err)
			}
			response, err = m.PatchFile(ctx, request)
		default:
			t.Fatalf("unexpected guest action: %+v", req.Args)
		}
		code := 0
		if err != nil {
			code = 1
			err = json.NewEncoder(streams.Stderr).Encode(v1.Error{Code: FileErrorCode(err), Message: err.Error()})
		} else {
			err = json.NewEncoder(streams.Stdout).Encode(response)
		}
		return ContainerResult{ExitCode: &code}, err
	}
	out, err := guestSearchFilesWith(ctx, run, "cid", SearchFilesRequest{Query: "OLD", IgnoreCase: true, Glob: "*.go"})
	if err != nil || len(out.Matches) != 1 || out.Matches[0].Text != "old old" {
		t.Fatalf("guest search: %+v %v", out, err)
	}
	if _, err := guestPatchFileWith(ctx, run, "cid", PatchFileRequest{Path: "file.go", OldText: "old"}); !errors.Is(err, ErrConflict) || err.Error() != "old_text is ambiguous; provide more context or set replace_all" {
		t.Fatalf("guest ambiguous conflict: %v", err)
	}
	if _, err := guestPatchFileWith(ctx, run, "cid", PatchFileRequest{Path: "missing", OldText: "old"}); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("guest not found: %v", err)
	}
	patch, err := guestPatchFileWith(ctx, run, "cid", PatchFileRequest{Path: "file.go", OldText: "old", NewText: "new", ReplaceAll: true})
	if err != nil || patch.Replacements != 2 || patch.Bytes != 7 {
		t.Fatalf("guest patch: %+v %v", patch, err)
	}
	if _, err := m.Upload("file.go", strings.NewReader("before\nNeedle_2\nneedle\nAfter")); err != nil {
		t.Fatal(err)
	}
	out, err = guestSearchFilesWith(ctx, run, "cid", SearchFilesRequest{Query: "needle", Regex: true, WholeWord: true, IgnoreCase: true, ContextLines: 1})
	if err != nil || len(out.Matches) != 1 || !slices.Equal(out.Matches[0].Before, []string{"Needle_2"}) || !slices.Equal(out.Matches[0].After, []string{"After"}) {
		t.Fatalf("guest extended search: %+v, %v", out, err)
	}
	if _, err := guestPatchFileWith(ctx, run, "cid", PatchFileRequest{Path: "file.go", OldText: "needle", NewText: "changed", IfMatchSHA256: testSHA256("stale")}); !errors.Is(err, ErrConflict) {
		t.Fatalf("guest stale hash: %v", err)
	}
	patch, err = guestPatchFileWith(ctx, run, "cid", PatchFileRequest{Path: "file.go", OldText: "needle", NewText: "changed", IfMatchSHA256: testSHA256("before\nNeedle_2\nneedle\nAfter")})
	if err != nil || patch.SHA256 != testSHA256("before\nNeedle_2\nchanged\nAfter") {
		t.Fatalf("guest checked patch: %+v, %v", patch, err)
	}
	for _, tc := range []struct {
		code string
		want error
	}{{"invalid_path", ErrInvalidPath}, {"invalid_request", ErrInvalidFileRequest}, {"too_large", ErrFileTooLarge}, {"not_found", os.ErrNotExist}, {"conflict", ErrConflict}, {"timeout", context.Canceled}} {
		if err := decodeGuestCodingError([]byte(`{"code":"` + tc.code + `","message":"detail"}`)); !errors.Is(err, tc.want) {
			t.Errorf("guest error %s: %v", tc.code, err)
		}
	}
	noRun := func(context.Context, string, Command, Streams) (ContainerResult, error) {
		t.Fatal("invalid request reached guest")
		return ContainerResult{}, io.EOF
	}
	if _, err := guestSearchFilesWith(ctx, noRun, "cid", SearchFilesRequest{Query: "x", Path: "../escape"}); !errors.Is(err, ErrInvalidPath) {
		t.Fatal(err)
	}
	if _, err := guestPatchFileWith(ctx, noRun, "cid", PatchFileRequest{Path: "file.go"}); !errors.Is(err, ErrInvalidFileRequest) {
		t.Fatal(err)
	}
	if _, err := guestSearchFilesWith(ctx, noRun, "cid", SearchFilesRequest{Query: "[", Regex: true}); !errors.Is(err, ErrInvalidFileRequest) {
		t.Fatal(err)
	}
	if _, err := guestPatchFileWith(ctx, noRun, "cid", PatchFileRequest{Path: "file.go", OldText: "old", IfMatchSHA256: "invalid"}); !errors.Is(err, ErrInvalidFileRequest) {
		t.Fatal(err)
	}
}
