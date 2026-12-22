package candidate

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCheckFilesRequiresExactlySixCanonicalAssets(t *testing.T) {
	dir := t.TempDir()
	put := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"SHA256SUMS", "BUILDINFO.txt", "gam-assets.json"} {
		put(name)
	}
	for _, target := range platforms {
		put(filename(target))
	}
	if err := checkFiles(dir); err != nil {
		t.Fatal(err)
	}
	put("gam-windows-amd64-copy.exe")
	if err := checkFiles(dir); err == nil {
		t.Fatal("duplicate candidate accepted")
	}
	if err := os.Remove(filepath.Join(dir, "gam-windows-amd64.exe")); err != nil {
		t.Fatal(err)
	}
	if err := checkFiles(dir); err == nil {
		t.Fatal("noncanonical replacement accepted")
	}
}
