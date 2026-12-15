package machine

import (
	"errors"
	"strings"
	"testing"
)

// BenchmarkLocalPatchFile alternates edits in the middle of a file. Both
// directions include reading, syncing, atomic publication and result hashing.
func BenchmarkLocalPatchFile(b *testing.B) {
	for _, tc := range []struct {
		name    string
		size    int
		checked bool
	}{
		{"4KiB", 4 << 10, false},
		{"256KiB", 256 << 10, false},
		{"1MiB", 1 << 20, false},
		{"1MiBChecked", 1 << 20, true},
		{"4MiB", MaxPatchFileBytes, false},
	} {
		b.Run(tc.name, func(b *testing.B) {
			old, next := "lookupCachedRecord", "lookupRecord"
			prefix := strings.Repeat("x", tc.size/2)
			suffix := strings.Repeat("y", tc.size-len(prefix)-len(old))
			source := prefix + old + suffix
			before, after := testSHA256(source), testSHA256(prefix+next+suffix)
			m, _ := codingMachine(b, map[string]string{"file": source})
			req := PatchFileRequest{Path: "file", OldText: old, NewText: next}
			ctx := b.Context()
			b.ReportAllocs()
			for b.Loop() {
				if tc.checked {
					req.IfMatchSHA256 = before
				}
				out, err := m.PatchFile(ctx, req)
				if err != nil || out.Replacements != 1 || out.SHA256 != after {
					b.Fatalf("PatchFile: %+v, %v", out, err)
				}
				req.OldText, req.NewText = req.NewText, req.OldText
				before, after = after, before
			}
		})
	}
}

// A stale edit still reads and searches the source but never writes a temp file.
func BenchmarkLocalPatchFileMiss(b *testing.B) {
	source := strings.Repeat("return value[i]\n", 1<<16)
	m, _ := codingMachine(b, map[string]string{"file": source})
	req := PatchFileRequest{Path: "file", OldText: "lookupRecord", NewText: "lookupCachedRecord"}
	ctx := b.Context()
	b.SetBytes(int64(len(source)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := m.PatchFile(ctx, req); !errors.Is(err, ErrConflict) {
			b.Fatalf("PatchFile: %v", err)
		}
	}
}
