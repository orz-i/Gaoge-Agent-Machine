package machine

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspaceFileOperations(t *testing.T) {
	dir := t.TempDir()
	m, err := OpenLocal(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.MkdirAll("docs"); err != nil {
		t.Fatal(err)
	}
	if n, err := m.Upload("docs/example.txt", strings.NewReader("hello")); err != nil || n != 5 {
		t.Fatalf("upload: %d %v", n, err)
	}
	var dst bytes.Buffer
	if n, err := m.Download("docs/example.txt", &dst); err != nil || n != 5 || dst.String() != "hello" {
		t.Fatalf("download: %d %q %v", n, dst.String(), err)
	}
	entries, err := m.List("docs")
	if err != nil || len(entries) != 1 || entries[0].Name != "example.txt" || entries[0].Size != 5 {
		t.Fatalf("list: %+v %v", entries, err)
	}
	if err := m.Remove("docs/example.txt"); err != nil {
		t.Fatal(err)
	}
	if err := m.Remove("."); err == nil {
		t.Fatal("root deletion accepted")
	}
}

func TestWorkspaceFileEscapeAndClose(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	secret := filepath.Join(outside, "file")
	if err := os.WriteFile(secret, []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	m, err := OpenLocal(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	for _, path := range []string{"../file", secret, "link/file"} {
		if _, err := m.Download(path, io.Discard); err == nil {
			t.Fatalf("read escape %s", path)
		}
		if _, err := m.Upload(path, strings.NewReader("changed")); err == nil {
			t.Fatalf("write escape %s", path)
		}
	}
	data, err := os.ReadFile(secret)
	if err != nil || string(data) != "outside" {
		t.Fatalf("outside modified: %q %v", data, err)
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := m.List("."); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed list: %v", err)
	}
}

type failedReader struct{}

func (failedReader) Read(p []byte) (int, error) { return 0, errors.New("source failed") }

func TestUploadPreservesOldFileOnFailure(t *testing.T) {
	m, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if _, err = m.Upload("file", strings.NewReader("original")); err != nil {
		t.Fatal(err)
	}
	if _, err = m.Upload("file", io.MultiReader(strings.NewReader("partial"), failedReader{})); err == nil {
		t.Fatal("expected failure")
	}
	var out bytes.Buffer
	if _, err = m.Download("file", &out); err != nil || out.String() != "original" {
		t.Fatalf("old file: %q %v", out.String(), err)
	}
	entries, err := m.List(".")
	if err != nil || len(entries) != 1 {
		t.Fatalf("temp leak: %+v %v", entries, err)
	}
}
