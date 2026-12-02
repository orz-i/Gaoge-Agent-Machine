package machine

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLocalBinding(t *testing.T) {
	dir := t.TempDir()
	m, err := OpenLocal(dir)
	if err != nil {
		t.Fatal(err)
	}
	info := m.Info()
	if info.ID == "" || info.Backend != "local" || info.State != Running {
		t.Fatalf("bad info: %+v", info)
	}
	if err := os.WriteFile(filepath.Join(dir, "keep"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if m.Info().State != Stopped {
		t.Fatal("binding did not stop")
	}
	if data, err := os.ReadFile(filepath.Join(dir, "keep")); err != nil || string(data) != "data" {
		t.Fatalf("workspace lost: %q %v", data, err)
	}
}

func TestLocalRequiresExistingWorkspace(t *testing.T) {
	if m, err := OpenLocal(""); err == nil {
		closeOwnedTestResource(t, m)
		t.Fatal("empty workspace accepted")
	}
	if m, err := OpenLocal(filepath.Join(t.TempDir(), "missing")); err == nil {
		closeOwnedTestResource(t, m)
		t.Fatal("nonexistent workspace accepted")
	}
}
