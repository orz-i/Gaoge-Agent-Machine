package candidate

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestIntelCandidateSealIsDeterministicBeforeFreeze(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	if err := os.WriteFile(src, []byte("package main\nfunc main() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "raw")
	cmd := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-o", bin, src)
	cmd.Env = append(os.Environ(), "GOOS=darwin", "GOARCH=amd64", "CGO_ENABLED=0", "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %s: %v", out, err)
	}
	raw, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	var previous []byte
	for _, name := range []string{"producer-path", "consumer-path"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, raw, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := sealIntelHelper(path); err != nil {
			t.Fatal(err)
		}
		sealed, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(sealed, raw) || (previous != nil && !bytes.Equal(sealed, previous)) {
			t.Fatalf("missing or path-dependent Intel seal")
		}
		previous = sealed
	}
}
