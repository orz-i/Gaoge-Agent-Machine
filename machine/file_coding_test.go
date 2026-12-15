package machine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

func codingMachine(t testing.TB, files map[string]string) (*Local, string) {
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

func TestSearchPatterns(t *testing.T) {
	t.Parallel()
	m, _ := codingMachine(t, map[string]string{"file": "cat\ncatfish\nCAT\ncat_2\n(a.b)\naxb\na.b\nfoo42\nbar7\nfoobar7\n"})
	for _, tc := range []struct {
		name  string
		req   SearchFilesRequest
		lines []int
	}{
		{"regex", SearchFilesRequest{Query: `^(foo|bar)\d+$`, Regex: true}, []int{8, 9}},
		{"regex ignore case", SearchFilesRequest{Query: "^CAT$", Regex: true, IgnoreCase: true}, []int{1, 3}},
		{"whole word", SearchFilesRequest{Query: "cat", WholeWord: true}, []int{1}},
		{"whole word ignore case", SearchFilesRequest{Query: "cat", WholeWord: true, IgnoreCase: true}, []int{1, 3}},
		{"whole word quotes literal", SearchFilesRequest{Query: "a.b", WholeWord: true}, []int{5, 7}},
		{"regex whole word alternation", SearchFilesRequest{Query: `cat|bar\d+`, Regex: true, WholeWord: true, IgnoreCase: true}, []int{1, 3, 9}},
		{"literal metacharacters", SearchFilesRequest{Query: "a.b"}, []int{5, 7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := m.SearchFiles(context.Background(), tc.req)
			var lines []int
			for _, match := range out.Matches {
				lines = append(lines, match.Line)
			}
			if err != nil || !reflect.DeepEqual(lines, tc.lines) {
				t.Fatalf("matches: %+v, %v; want lines %v", out, err, tc.lines)
			}
		})
	}
	for _, req := range []SearchFilesRequest{
		{Query: "[", Regex: true},
		{Query: `(?=cat)`, Regex: true},
		{Query: "cat", ContextLines: -1},
		{Query: "cat", ContextLines: 6},
	} {
		if _, err := m.SearchFiles(context.Background(), req); !errors.Is(err, ErrInvalidFileRequest) {
			t.Errorf("invalid request %+v: %v", req, err)
		}
	}
}

func TestSearchContextLines(t *testing.T) {
	t.Parallel()
	lines := []string{"hit first", "before", "", "hit middle", "hit adjacent", "after", "hit last"}
	m, _ := codingMachine(t, map[string]string{"file": strings.Join(lines, "\r\n") + "\r\n"})
	for contextLines := 0; contextLines <= 5; contextLines++ {
		out, err := m.SearchFiles(context.Background(), SearchFilesRequest{Query: "hit", ContextLines: contextLines})
		if err != nil || len(out.Matches) != 4 || out.Truncated {
			t.Fatalf("context %d: %+v, %v", contextLines, out, err)
		}
		for _, match := range out.Matches {
			index := match.Line - 1
			before := lines[max(0, index-contextLines):index]
			after := lines[index+1 : min(len(lines), index+1+contextLines)]
			if !slices.Equal(match.Before, before) || !slices.Equal(match.After, after) {
				t.Fatalf("context %d, match %+v; want before %q, after %q", contextLines, match, before, after)
			}
			if contextLines == 0 && (match.Before != nil || match.After != nil) {
				t.Fatalf("zero context must omit arrays: %+v", match)
			}
		}
	}
	// An extra match immediately after the last retained one must not cut
	// short the retained match's following context.
	out, err := m.SearchFiles(context.Background(), SearchFilesRequest{Query: "hit", ContextLines: 5, MaxResults: 1})
	if err != nil || !out.Truncated || len(out.Matches) != 1 || !slices.Equal(out.Matches[0].After, lines[1:6]) {
		t.Fatalf("truncated context: %+v, %v", out, err)
	}
}

func TestSearchOverlappingContextAtLimit(t *testing.T) {
	t.Parallel()
	lines := strings.Fields("hit-a hit-b hit-c hit-d hit-e hit-f hit-g hit-h hit-i hit-j hit-k hit-l hit-m")
	m, _ := codingMachine(t, map[string]string{"file": strings.Join(lines, "\n")})
	req := SearchFilesRequest{Query: "hit", ContextLines: 5, MaxResults: 7}
	out, err := m.SearchFiles(t.Context(), req)
	if err != nil || !out.Truncated || len(out.Matches) != req.MaxResults {
		t.Fatalf("overlapping context: %+v, %v", out, err)
	}
	for i, match := range out.Matches {
		before := lines[max(0, i-req.ContextLines):i]
		after := lines[i+1 : i+1+req.ContextLines]
		if match.Text != lines[i] || !slices.Equal(match.Before, before) || !slices.Equal(match.After, after) {
			t.Fatalf("match %d: %+v, want %q with %q before and %q after", i, match, lines[i], before, after)
		}
	}
}

func TestSearchContextBoundsAndUTF8(t *testing.T) {
	t.Parallel()
	longLine := strings.Repeat("界", 300)
	m, _ := codingMachine(t, map[string]string{"file": longLine + "\ninvalid\xff\nhit\n" + longLine + "\ninvalid\xfe"})
	out, err := m.SearchFiles(context.Background(), SearchFilesRequest{Query: "hit", ContextLines: 2})
	if err != nil || len(out.Matches) != 1 || len(out.Matches[0].Before) != 2 || len(out.Matches[0].After) != 2 {
		t.Fatalf("context: %+v, %v", out, err)
	}
	for _, line := range append(out.Matches[0].Before, out.Matches[0].After...) {
		if len(line) > MaxSearchLineBytes || !utf8.ValidString(line) {
			t.Fatalf("invalid context line: %q", line)
		}
	}
}

func TestSearchFullLinesAndFileBoundaries(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("界", 30000)
	m, _ := codingMachine(t, map[string]string{
		"a": "first\r\n" + strings.Repeat("\xff", 600) + "ok\r\n" + long + "hit\r\nlast\r",
		"b": "other\nhit\n\nend\n",
		"c": "hit\r",
	})
	// Match on the full line, then clip the returned text on a rune boundary.
	// Reading later files must not overwrite the first match or its context.
	want := []SearchFileMatch{
		{Path: "a", Line: 3, Text: strings.Repeat("界", MaxSearchLineBytes/3), Before: []string{"first", "\ufffdok"}, After: []string{"last"}},
		{Path: "b", Line: 2, Text: "hit", Before: []string{"other"}, After: []string{"", "end"}},
		{Path: "c", Line: 1, Text: "hit"},
	}
	for _, req := range []SearchFilesRequest{
		{Query: "hit$", Regex: true, ContextLines: 2},
		{Query: "HIT", IgnoreCase: true, ContextLines: 2},
	} {
		out, err := m.SearchFiles(t.Context(), req)
		if err != nil || out.Truncated || !reflect.DeepEqual(out.Matches, want) {
			t.Fatalf("full-line search %+v: %+v, %v", req, out, err)
		}
	}
}

func TestSearchLiteralCaseAndInvalidUTF8(t *testing.T) {
	t.Parallel()
	m, _ := codingMachine(t, map[string]string{"file": "Σ\nς\nσ\n\xff\xfe\n"})
	for _, tc := range []struct {
		req   SearchFilesRequest
		lines []int
	}{
		// Lowercasing distinguishes final sigma, but regex folding does not.
		{SearchFilesRequest{Query: "Σ", IgnoreCase: true}, []int{1, 3}},
		{SearchFilesRequest{Query: "Σ", IgnoreCase: true, Regex: true}, []int{1, 2, 3}},
		{SearchFilesRequest{Query: "\ufffd"}, nil},
		{SearchFilesRequest{Query: "\ufffd\ufffd", IgnoreCase: true}, []int{4}},
	} {
		out, err := m.SearchFiles(t.Context(), tc.req)
		var lines []int
		for _, match := range out.Matches {
			lines = append(lines, match.Line)
		}
		if err != nil || !slices.Equal(lines, tc.lines) {
			t.Fatalf("%+v: got lines %v, %v; want %v", tc.req, lines, err, tc.lines)
		}
	}
}

func TestSearchBinaryPrefix(t *testing.T) {
	t.Parallel()
	m, _ := codingMachine(t, map[string]string{
		"binary": strings.Repeat("x", 8191) + "\x00\nhit",
		"text":   strings.Repeat("x", 8192) + "\x00\nhit",
	})
	out, err := m.SearchFiles(t.Context(), SearchFilesRequest{Query: "hit"})
	if err != nil || !reflect.DeepEqual(out.Matches, []SearchFileMatch{{Path: "text", Line: 2, Text: "hit"}}) {
		t.Fatalf("binary prefix: %+v, %v", out, err)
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
		{name: "grow middle", data: "pre-old-post", old: "old", replacement: "longer", want: "pre-longer-post", count: 1},
		{name: "grow beyond read buffer", data: "pre-old-post", old: "old", replacement: strings.Repeat("z", 8192), want: "pre-" + strings.Repeat("z", 8192) + "-post", count: 1},
		{name: "nonoverlapping", data: "aaaaa", old: "aaa", replacement: "b", want: "baa", count: 1},
		{name: "nonoverlapping all", data: "aaaaa", old: "aa", replacement: "bbb", all: true, want: "bbbbbba", count: 2},
		{name: "ambiguous", data: "old old", old: "old", replacement: "new", kind: ErrConflict, message: "old_text is ambiguous; provide more context or set replace_all"},
		{name: "not found", data: "other", old: "old", kind: ErrConflict, message: "old_text not found"},
		{name: "replace all", data: "old old", old: "old", replacement: "new", all: true, want: "new new", count: 2},
		{name: "empty old", data: "data", kind: ErrInvalidFileRequest},
		{name: "binary", data: "old\x00binary", old: "old", kind: ErrInvalidFileRequest},
		{name: "binary past probe", data: strings.Repeat("x", 8192) + "old\x00", old: "old", kind: ErrInvalidFileRequest},
		{name: "oversize", data: "old" + strings.Repeat("x", MaxPatchFileBytes), old: "old", kind: ErrFileTooLarge},
		{name: "exact limit", data: "old" + strings.Repeat("x", MaxPatchFileBytes-3), old: "old", replacement: "new", want: "new" + strings.Repeat("x", MaxPatchFileBytes-3), count: 1},
		{name: "oversize all", data: "oldold", old: "old", replacement: strings.Repeat("x", MaxPatchFileBytes/2+1), all: true, kind: ErrFileTooLarge},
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
			} else if err != nil || out.Path != "file" || out.Replacements != tc.count || out.Bytes != int64(len(tc.want)) || out.SHA256 != testSHA256(tc.want) {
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

func testSHA256(data string) string {
	digest := sha256.Sum256([]byte(data))
	return hex.EncodeToString(digest[:])
}

func TestPatchFileSHA256Precondition(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, hash string
		kind       error
	}{
		{"matching", testSHA256("old"), nil},
		{"uppercase", strings.ToUpper(testSHA256("old")), nil},
		{"stale", testSHA256("older"), ErrConflict},
		{"short hex", strings.Repeat("a", 63), ErrInvalidFileRequest},
		{"long hex", strings.Repeat("a", 65), ErrInvalidFileRequest},
		{"invalid hex", strings.Repeat("g", 64), ErrInvalidFileRequest},
		{"whitespace", " " + testSHA256("old"), ErrInvalidFileRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, dir := codingMachine(t, map[string]string{"file": "old"})
			out, err := m.PatchFile(context.Background(), PatchFileRequest{Path: "file", OldText: "old", NewText: "new", IfMatchSHA256: tc.hash})
			want := "new"
			if tc.kind != nil {
				want = "old"
				if !errors.Is(err, tc.kind) {
					t.Fatalf("patch error: %v; want %v", err, tc.kind)
				}
				if errors.Is(tc.kind, ErrConflict) && err.Error() != "file modified since last read (sha256 mismatch)" {
					t.Fatalf("conflict: %v", err)
				}
			} else if err != nil || out.SHA256 != testSHA256(want) {
				t.Fatalf("patch: %+v, %v", out, err)
			}
			data, err := os.ReadFile(filepath.Join(dir, "file"))
			if err != nil || string(data) != want {
				t.Fatalf("content: %q, %v", data, err)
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
