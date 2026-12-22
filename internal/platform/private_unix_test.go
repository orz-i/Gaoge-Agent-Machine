//go:build darwin || linux

package platform

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrivateStateRejectsSymlinks(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "private", "status")
	if err := WritePrivateFile(path, []byte("test")); err != nil {
		t.Fatal(err)
	}
	fileLink, dirLink := filepath.Join(dir, "file"), filepath.Join(dir, "dir")
	if err := os.Symlink(path, fileLink); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(path), dirLink); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadPrivateFile(fileLink); err == nil {
		t.Fatal("file symlink accepted")
	}
	if err := CheckPrivateDir(dirLink); err == nil {
		t.Fatal("directory symlink accepted")
	}
}
