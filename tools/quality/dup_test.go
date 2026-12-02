package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDuplicateInputsRejectPartialScanEvenWithSmallFiles(t *testing.T) {
	for _, tc := range []struct {
		name, large, want string
	}{
		{"size", strings.Repeat("x", 65), "maxSize"},
		{"lines", "package fixture\n// one\n// two\n", "maxLines"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Mkdir(filepath.Join(root, "machine"), 0o700); err != nil {
				t.Fatal(err)
			}
			for name, content := range map[string]string{
				".jscpd.json":      `{"path":["machine"],"maxSize":"64b","maxLines":2}`,
				"machine/a.go":     "package fixture\n",
				"machine/large.go": tc.large,
			} {
				if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			r := &runner{root: root}
			if err := r.checkProductionDuplicateInputs(); err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "large.go") {
				t.Fatalf("partial scan was not rejected: %v", err)
			}
		})
	}
}

func TestDuplicateInputsLeaveTestsOutsideProductionGate(t *testing.T) {
	root := t.TempDir()
	for name, content := range map[string]string{
		".jscpd.json":   `{"path":["."],"maxSize":"64b","maxLines":2}`,
		"fixture.go":    "package fixture\n",
		"large_test.go": strings.Repeat("// test\n", 100),
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := &runner{root: root}
	if err := r.checkProductionDuplicateInputs(); err != nil {
		t.Fatal(err)
	}
}

func TestDuplicateInputsCoverFutureTopLevelPackages(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".jscpd.json"), []byte(`{"path":["."],"maxSize":"64b","maxLines":2}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{".git", ".cache", ".claude", "dist"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, dir, "ignored.go"), []byte(strings.Repeat("x", 100)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r := &runner{root: root}
	if err := r.checkProductionDuplicateInputs(); err != nil {
		t.Fatalf("excluded artifacts entered production guard: %v", err)
	}
	if err := os.Mkdir(filepath.Join(root, "future"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "future", "new.go"), []byte(strings.Repeat("x", 100)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.checkProductionDuplicateInputs(); err == nil || !strings.Contains(err.Error(), "new.go") {
		t.Fatalf("future package escaped the production guard: %v", err)
	}
}

func TestDuplicateFileLimitBoundariesIncludeLastUnterminatedLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fixture.go")
	for _, tc := range []struct {
		content            string
		maxBytes, maxLines uint64
		pass               bool
	}{
		{"x\ny\n", 4, 2, true},
		{"x\ny", 3, 2, true},
		{"x\ny", 3, 1, false},
		{"x\ny\n", 3, 2, false},
	} {
		if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := checkDuplicateFileLimits(path, tc.maxBytes, tc.maxLines); (err == nil) != tc.pass {
			t.Errorf("content=%q, bytes=%d, lines=%d: %v", tc.content, tc.maxBytes, tc.maxLines, err)
		}
	}
}

func TestDuplicateInputsRequireExplicitValidLimits(t *testing.T) {
	root := t.TempDir()
	for _, config := range []string{
		`{`, `{}`, `{"path":["."],"maxSize":"10mb"}`,
		`{"path":["."],"maxSize":"nonsense","maxLines":100}`,
		`{"path":["missing"],"maxSize":"10mb","maxLines":100}`,
	} {
		if err := os.WriteFile(filepath.Join(root, ".jscpd.json"), []byte(config), 0o600); err != nil {
			t.Fatal(err)
		}
		r := &runner{root: root}
		if err := r.checkProductionDuplicateInputs(); err == nil {
			t.Errorf("accepted invalid config %s", config)
		}
	}
}

func TestDuplicateSizeUsesJSCPDBinaryUnits(t *testing.T) {
	for _, tc := range []struct {
		size string
		want uint64
	}{
		{"10mb", 10 << 20},
		{"1kb", 1 << 10},
		{"2g", 2 << 30},
		{"64b", 64},
		{"64", 64},
		{" 10MB ", 10 << 20},
	} {
		if got, err := duplicateSizeBytes(tc.size); err != nil || got != tc.want {
			t.Errorf("size %q = %d, %v; want %d", tc.size, got, err, tc.want)
		}
	}
	for _, size := range []string{"", "0", "-1mb", "abc", "1tb", "18446744073709551615mb"} {
		if _, err := duplicateSizeBytes(size); err == nil {
			t.Errorf("accepted invalid size %q", size)
		}
	}
}
