package machine

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

func codingMachine(t *testing.T, files map[string]string) (*Local, string) {
	t.Helper()
	dir := t.TempDir()
	for name, data := range files {
		name = filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m, err := OpenLocal(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeOwnedTestResource(t, m) })
	return m, dir
}

func TestSearchFiles(t *testing.T) {
	t.Parallel()
	m, _ := codingMachine(t, map[string]string{
		"a.go":                  "Needle\nneedle twice needle\r\nother\n",
		"b.txt":                 "needle\n",
		"sub/c.go":              "first\nneedle in sub\n",
		".git/config":           "needle\n",
		"sub/.git/config":       "needle\n",
		"node_modules/pkg/a.go": "needle\n",
		"binary.go":             "needle\x00binary",
		"large.go":              "needle" + strings.Repeat("x", MaxSearchFileBytes),
	})
	for _, tc := range []struct {
		name string
		req  SearchFilesRequest
		want []SearchFileMatch
	}{
		{"substring", SearchFilesRequest{Query: "needle"}, []SearchFileMatch{{Path: "a.go", Line: 2, Text: "needle twice needle"}, {Path: "b.txt", Line: 1, Text: "needle"}, {Path: "sub/c.go", Line: 2, Text: "needle in sub"}}},
		{"ignore case", SearchFilesRequest{Query: "NEEDLE", IgnoreCase: true, Glob: "*.go"}, []SearchFileMatch{{Path: "a.go", Line: 1, Text: "Needle"}, {Path: "a.go", Line: 2, Text: "needle twice needle"}, {Path: "sub/c.go", Line: 2, Text: "needle in sub"}}},
		{"relpath glob", SearchFilesRequest{Query: "needle", Glob: "sub/*.go"}, []SearchFileMatch{{Path: "sub/c.go", Line: 2, Text: "needle in sub"}}},
		{"subdirectory", SearchFilesRequest{Query: "needle", Path: "sub"}, []SearchFileMatch{{Path: "sub/c.go", Line: 2, Text: "needle in sub"}}},
		{"no matches", SearchFilesRequest{Query: "absent"}, []SearchFileMatch{}},
		{"excluded start", SearchFilesRequest{Query: "needle", Path: ".git"}, []SearchFileMatch{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := m.SearchFiles(context.Background(), tc.req)
			if err != nil || out.Truncated || !reflect.DeepEqual(out.Matches, tc.want) {
				t.Fatalf("SearchFiles = %+v, %v; want %+v", out, err, tc.want)
			}
		})
	}
}

func TestSearchLimitsAndLineText(t *testing.T) {
	t.Parallel()
	m, _ := codingMachine(t, map[string]string{"lines": strings.Repeat("needle\n", 201)})
	for _, tc := range []struct{ limit, want int }{{0, 50}, {3, 3}, {999, 200}} {
		out, err := m.SearchFiles(context.Background(), SearchFilesRequest{Query: "needle", MaxResults: tc.limit})
		if err != nil || !out.Truncated || len(out.Matches) != tc.want {
			t.Fatalf("limit %d: %+v, %v", tc.limit, out, err)
		}
	}
	if _, err := m.Upload("lines", strings.NewReader(strings.Repeat("needle\n", 200))); err != nil {
		t.Fatal(err)
	}
	out, err := m.SearchFiles(context.Background(), SearchFilesRequest{Query: "needle", MaxResults: 200})
	if err != nil || out.Truncated || len(out.Matches) != 200 {
		t.Fatalf("exact limit: %+v, %v", out, err)
	}
	longLine := "needle " + strings.Repeat("界", 300)
	if _, err := m.Upload("lines", strings.NewReader(longLine)); err != nil {
		t.Fatal(err)
	}
	out, err = m.SearchFiles(context.Background(), SearchFilesRequest{Query: "needle"})
	if err != nil || len(out.Matches) != 1 || len(out.Matches[0].Text) > 512 || !utf8.ValidString(out.Matches[0].Text) {
		t.Fatalf("UTF-8 line limit: %+v, %v", out, err)
	}
	if _, err := m.Upload("lines", strings.NewReader("needle"+strings.Repeat("x", MaxSearchFileBytes-6))); err != nil {
		t.Fatal(err)
	}
	if out, err = m.SearchFiles(context.Background(), SearchFilesRequest{Query: "needle"}); err != nil || len(out.Matches) != 1 {
		t.Fatalf("1 MiB single line: %+v, %v", out, err)
	}
}

func TestSearchSkipsGitMetadataFiles(t *testing.T) {
	t.Parallel()
	m, _ := codingMachine(t, map[string]string{".git": "needle", "node_modules": "needle"})
	out, err := m.SearchFiles(context.Background(), SearchFilesRequest{Query: "needle"})
	if err != nil || len(out.Matches) != 0 {
		t.Fatalf("excluded metadata files were searched: %+v %v", out, err)
	}
}

func TestCodingFileValidationAndConfinement(t *testing.T) {
	t.Parallel()
	m, dir := codingMachine(t, map[string]string{"file": "needle"})
	_, outside := codingMachine(t, map[string]string{"secret": "needle"})
	if err := os.Symlink(outside, filepath.Join(dir, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "secret"), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../secret", outside, "escape", "escape/secret", "link", "bad\x00path"} {
		if _, err := m.SearchFiles(context.Background(), SearchFilesRequest{Query: "needle", Path: name}); err == nil {
			t.Errorf("search escape accepted: %q", name)
		}
		if _, err := m.PatchFile(context.Background(), PatchFileRequest{Path: name, OldText: "needle", NewText: "changed"}); err == nil {
			t.Errorf("patch escape accepted: %q", name)
		}
	}
	out, err := m.SearchFiles(context.Background(), SearchFilesRequest{Query: "needle"})
	if err != nil || len(out.Matches) != 1 || out.Matches[0].Path != "file" {
		t.Fatalf("symlinks were not skipped: %+v, %v", out, err)
	}
	for _, req := range []SearchFilesRequest{{}, {Query: strings.Repeat("界", 257)}, {Query: "x", Glob: "["}, {Query: "x", MaxResults: -1}, {Query: "x", Path: "file"}} {
		if _, err := m.SearchFiles(context.Background(), req); !errors.Is(err, ErrInvalidFileRequest) {
			t.Errorf("invalid search %+v: %v", req, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := m.SearchFiles(ctx, SearchFilesRequest{Query: "needle"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel search: %v", err)
	}
	if _, err := m.PatchFile(ctx, PatchFileRequest{Path: "file", OldText: "needle", NewText: "changed"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel patch: %v", err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SearchFiles(context.Background(), SearchFilesRequest{Query: "needle"}); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed search: %v", err)
	}
	if _, err := m.PatchFile(context.Background(), PatchFileRequest{Path: "file", OldText: "needle"}); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed patch: %v", err)
	}
}

func TestPatchFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, data, old, replacement, want, message string
		all                                         bool
		count                                       int
		kind                                        error
	}{
		{name: "single", data: "before\nold\nafter", old: "old", replacement: "new", want: "before\nnew\nafter", count: 1},
		{name: "multiline", data: "a\nb\nc", old: "a\nb", replacement: "x\ny", want: "x\ny\nc", count: 1},
		{name: "delete", data: "old", old: "old", want: "", count: 1},
		{name: "ambiguous", data: "old old", old: "old", replacement: "new", kind: ErrConflict, message: "old_text is ambiguous; provide more context or set replace_all"},
		{name: "not found", data: "other", old: "old", kind: ErrConflict, message: "old_text not found"},
		{name: "replace all", data: "old old", old: "old", replacement: "new", all: true, want: "new new", count: 2},
		{name: "empty old", data: "data", kind: ErrInvalidFileRequest},
		{name: "binary", data: "old\x00binary", old: "old", kind: ErrInvalidFileRequest},
		{name: "binary past probe", data: strings.Repeat("x", 8192) + "old\x00", old: "old", kind: ErrInvalidFileRequest},
		{name: "oversize", data: "old" + strings.Repeat("x", MaxPatchFileBytes), old: "old", kind: ErrFileTooLarge},
		{name: "oversize result", data: "old", old: "old", replacement: strings.Repeat("x", MaxPatchFileBytes+1), kind: ErrFileTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, dir := codingMachine(t, map[string]string{"file": tc.data})
			out, err := m.PatchFile(context.Background(), PatchFileRequest{Path: "file", OldText: tc.old, NewText: tc.replacement, ReplaceAll: tc.all})
			want := tc.want
			if tc.kind != nil {
				want = tc.data
				if !errors.Is(err, tc.kind) || (tc.message != "" && err.Error() != tc.message) {
					t.Fatalf("patch error = %v; want %v, %q", err, tc.kind, tc.message)
				}
			} else if err != nil || out.Path != "file" || out.Replacements != tc.count || out.Bytes != int64(len(tc.want)) {
				t.Fatalf("patch = %+v, %v", out, err)
			}
			data, err := os.ReadFile(filepath.Join(dir, "file"))
			if err != nil || string(data) != want {
				t.Fatalf("unexpected file content (length %d), error %v", len(data), err)
			}
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 1 {
				t.Fatalf("patch temp leak: %v, %v", entries, err)
			}
		})
	}
}

func TestPatchPublishesNewFileAtomically(t *testing.T) {
	t.Parallel()
	m, dir := codingMachine(t, map[string]string{"file": "old content"})
	old, err := openPatchTestReader(filepath.Join(dir, "file"))
	if err != nil {
		t.Fatal(err)
	}
	defer closeOwnedTestResource(t, old)
	before, err := old.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.PatchFile(context.Background(), PatchFileRequest{Path: "file", OldText: "old", NewText: "new"}); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(filepath.Join(dir, "file"))
	if err != nil || os.SameFile(before, after) || before.Mode().Perm() != after.Mode().Perm() {
		t.Fatalf("patch did not replace the inode with preserved permissions: %v", err)
	}
	data, err := io.ReadAll(old)
	if err != nil || string(data) != "old content" {
		t.Fatalf("existing reader saw in-place changes: %q, %v", data, err)
	}
}

func TestConcurrentPatchesHaveOneWinner(t *testing.T) {
	t.Parallel()
	m, _ := codingMachine(t, map[string]string{"file": "old"})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			_, err := m.PatchFile(context.Background(), PatchFileRequest{Path: "file", OldText: "old", NewText: "new"})
			results <- err
		})
	}
	wg.Wait()
	close(results)
	winners, conflicts := 0, 0
	for err := range results {
		if err == nil {
			winners++
		} else if errors.Is(err, ErrConflict) {
			conflicts++
		} else {
			t.Fatal(err)
		}
	}
	if winners != 1 || conflicts != 1 {
		t.Fatalf("winners=%d conflicts=%d", winners, conflicts)
	}
}
