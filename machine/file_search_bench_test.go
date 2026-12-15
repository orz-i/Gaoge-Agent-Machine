package machine

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func openSearchBenchmark(b *testing.B, dir string) *Local {
	b.Helper()
	m, err := OpenLocal(dir)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := m.Close(); err != nil {
			b.Error(err)
		}
	})
	return m
}

// BenchmarkLocalSearchFiles includes the directory walk and file reads. Each
// fourth file contains a single hit surrounded by unrelated source lines.
func BenchmarkLocalSearchFiles(b *testing.B) {
	const files = 32
	dir := b.TempDir()
	var size int64
	for i := range files {
		var src strings.Builder
		for j := range 1024 {
			if i%4 == 0 && j == 512 {
				src.WriteString("\treturn lookupRecord(ctx, recordID)\n")
			} else {
				fmt.Fprintf(&src, "\tcache.Store(keys[%d], records[%d])\n", j, j)
			}
		}
		name := filepath.Join(dir, fmt.Sprintf("records_%02d.go", i))
		if err := os.WriteFile(name, []byte(src.String()), 0o600); err != nil {
			b.Fatal(err)
		}
		size += int64(src.Len())
	}
	m := openSearchBenchmark(b, dir)
	for _, tc := range []struct {
		name string
		req  SearchFilesRequest
		hits int
	}{
		{"Miss", SearchFilesRequest{Query: "deleteRecord"}, 0},
		{"Sparse", SearchFilesRequest{Query: "lookupRecord"}, files / 4},
		{"Context", SearchFilesRequest{Query: "lookupRecord", ContextLines: 3}, files / 4},
		{"Regex", SearchFilesRequest{Query: `lookupRecord\(ctx, \w+\)`, Regex: true}, files / 4},
		{"IgnoreCase", SearchFilesRequest{Query: "LOOKUPRECORD", IgnoreCase: true}, files / 4},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(size)
			ctx := b.Context()
			for b.Loop() {
				out, err := m.SearchFiles(ctx, tc.req)
				if err != nil || out.Truncated || len(out.Matches) != tc.hits {
					b.Fatalf("SearchFiles: %d hits, truncated=%t, err=%v", len(out.Matches), out.Truncated, err)
				}
			}
		})
	}
}

func BenchmarkLocalSearchFilesOverlap(b *testing.B) {
	for _, tc := range []struct{ name, line string }{
		{"Short", "// line of text: needle\n"},
		{"Long", strings.Repeat("x", 500) + "needle\n"},
	} {
		b.Run(tc.name, func(b *testing.B) {
			dir := b.TempDir()
			data := []byte(strings.Repeat(tc.line, 256))
			if err := os.WriteFile(filepath.Join(dir, "many.txt"), data, 0o600); err != nil {
				b.Fatal(err)
			}
			m := openSearchBenchmark(b, dir)
			req := SearchFilesRequest{Query: "needle", ContextLines: 5, MaxResults: 200}
			ctx := b.Context()
			b.ReportAllocs()
			for b.Loop() {
				out, err := m.SearchFiles(ctx, req)
				if err != nil || !out.Truncated || len(out.Matches) != req.MaxResults || len(out.Matches[req.MaxResults-1].After) != req.ContextLines {
					b.Fatalf("SearchFiles: %d hits, truncated=%t, err=%v", len(out.Matches), out.Truncated, err)
				}
			}
		})
	}
}
