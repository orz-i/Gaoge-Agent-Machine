package machine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func closeOwnedTestResource(t testing.TB, closer io.Closer) {
	t.Helper()
	if err := closer.Close(); err != nil {
		t.Errorf("close test resource: %v", err)
	}
}

func TestWorkspaceFileOperations(t *testing.T) {
	dir := t.TempDir()
	m, err := OpenLocal(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer closeOwnedTestResource(t, m)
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
	if err := os.WriteFile(secret, []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	m, err := OpenLocal(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer closeOwnedTestResource(t, m)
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

type gatedReader struct{ entered, release chan struct{} }

func (r gatedReader) Read(p []byte) (int, error) {
	close(r.entered)
	<-r.release
	return copy(p, "changed"), io.EOF
}

func TestCloseDoesNotWaitForBlockedUpload(t *testing.T) {
	dir := t.TempDir()
	m, err := OpenLocal(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer closeOwnedTestResource(t, m)
	if _, err = m.Upload("file", strings.NewReader("original")); err != nil {
		t.Fatal(err)
	}
	r := gatedReader{make(chan struct{}), make(chan struct{})}
	done := make(chan error, 1)
	go func() { _, err := m.Upload("file", r); done <- err }()
	<-r.entered
	closed := make(chan error, 1)
	go func() { closed <- m.Close() }()
	select {
	case err = <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		close(r.release)
		<-done
		t.Fatal("close blocked on caller input")
	}
	close(r.release)
	if err = <-done; !errors.Is(err, ErrClosed) {
		t.Fatalf("upload after close: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "file"))
	if err != nil || string(data) != "original" {
		t.Fatalf("file changed: %q %v", data, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("upload temp leak: %v %v", entries, err)
	}
}

type gatedWriter struct{ entered, release chan struct{} }

func (w gatedWriter) Write(p []byte) (int, error) {
	close(w.entered)
	<-w.release
	return len(p), nil
}

func TestCloseDoesNotWaitForBlockedDownload(t *testing.T) {
	m, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeOwnedTestResource(t, m)
	if _, err = m.Upload("file", strings.NewReader("data")); err != nil {
		t.Fatal(err)
	}
	w := gatedWriter{make(chan struct{}), make(chan struct{})}
	done := make(chan error, 1)
	go func() { _, err := m.Download("file", w); done <- err }()
	<-w.entered
	closed := make(chan error, 1)
	go func() { closed <- m.Close() }()
	select {
	case err = <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		close(w.release)
		<-done
		t.Fatal("close blocked on caller output")
	}
	close(w.release)
	if err = <-done; !errors.Is(err, ErrClosed) {
		t.Fatalf("download after close: %v", err)
	}
}

type failedReader struct{}

func (failedReader) Read(p []byte) (int, error) { return 0, errors.New("source failed") }

func TestUploadPreservesOldFileOnFailure(t *testing.T) {
	m, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeOwnedTestResource(t, m)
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

func TestUploadWithLimit(t *testing.T) {
	m, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeOwnedTestResource(t, m)
	if _, err := m.Upload("file", strings.NewReader("original")); err != nil {
		t.Fatal(err)
	}
	if n, err := m.UploadWithLimit("file", strings.NewReader("123456"), 5); n != 6 || !errors.Is(err, ErrUploadLimit) {
		t.Fatalf("oversized upload = %d, %v; want limit error", n, err)
	}
	var got bytes.Buffer
	if _, err := m.Download("file", &got); err != nil || got.String() != "original" {
		t.Fatalf("oversized upload replaced old file: %q, %v", got.String(), err)
	}
	if n, err := m.UploadWithLimit("file", strings.NewReader("12345"), 5); n != 5 || err != nil {
		t.Fatalf("upload at configured limit = %d, %v", n, err)
	}
}

func TestUploadWithOptions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, path, hash, payload string
		limit                     int64
		kind                      error
	}{
		{name: "matching", path: "file", hash: testSHA256("original"), payload: "new"},
		{name: "uppercase", path: "file", hash: strings.ToUpper(testSHA256("original")), payload: "new"},
		{name: "empty file", path: "file", hash: testSHA256("original")},
		{name: "unchecked create", path: "new", payload: "created"},
		{name: "mismatch", path: "file", hash: testSHA256("stale"), payload: "new", kind: ErrConflict},
		{name: "missing", path: "missing", hash: testSHA256("original"), payload: "new", kind: ErrConflict},
		{name: "missing parent", path: "missing/parent/file", hash: testSHA256("original"), payload: "new", kind: ErrConflict},
		{name: "invalid hex", path: "file", hash: strings.Repeat("z", 64), payload: "new", kind: ErrInvalidFileRequest},
		{name: "short hex", path: "file", hash: "abc", payload: "new", kind: ErrInvalidFileRequest},
		{name: "limit", path: "file", hash: testSHA256("original"), payload: "too long", limit: 3, kind: ErrUploadLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, dir := codingMachine(t, map[string]string{"file": "original"})
			n, hash, err := m.UploadWithOptions(tc.path, strings.NewReader(tc.payload), UploadOptions{MaxBytes: tc.limit, IfMatchSHA256: tc.hash})
			if tc.kind != nil {
				if !errors.Is(err, tc.kind) || hash != "" {
					t.Fatalf("upload: %d, %q, %v; want %v", n, hash, err, tc.kind)
				}
				data, err := os.ReadFile(filepath.Join(dir, "file"))
				if err != nil || string(data) != "original" {
					t.Fatalf("conflict modified original: %q, %v", data, err)
				}
			} else {
				if err != nil || n != int64(len(tc.payload)) || hash != testSHA256(tc.payload) {
					t.Fatalf("upload: %d, %q, %v", n, hash, err)
				}
				data, err := os.ReadFile(filepath.Join(dir, tc.path))
				if err != nil || string(data) != tc.payload {
					t.Fatalf("published content: %q, %v", data, err)
				}
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), ".gam-upload-") {
					t.Fatalf("temporary upload leaked: %s", entry.Name())
				}
			}
			if tc.name == "missing" {
				if _, err := os.Stat(filepath.Join(dir, tc.path)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("checked upload created missing target: %v", err)
				}
			}
		})
	}
}

func TestUploadChecksSHA256AfterStreaming(t *testing.T) {
	t.Parallel()
	m, dir := codingMachine(t, map[string]string{"file": "original"})
	r := gatedReader{make(chan struct{}), make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, _, err := m.UploadWithOptions("file", r, UploadOptions{IfMatchSHA256: testSHA256("original")})
		done <- err
	}()
	<-r.entered
	_, patchErr := m.PatchFile(context.Background(), PatchFileRequest{Path: "file", OldText: "original", NewText: "patched"})
	close(r.release)
	if err := <-done; !errors.Is(err, ErrConflict) {
		t.Fatalf("upload ignored intervening patch: %v", err)
	}
	if patchErr != nil {
		t.Fatal(patchErr)
	}
	data, err := os.ReadFile(filepath.Join(dir, "file"))
	if err != nil || string(data) != "patched" {
		t.Fatalf("upload replaced intervening patch: %q, %v", data, err)
	}
}

func TestCheckedUploadAndPatchHaveOneWinner(t *testing.T) {
	t.Parallel()
	m, _ := codingMachine(t, map[string]string{"file": "original"})
	var wg sync.WaitGroup
	results := make(chan error, 2)
	start := make(chan struct{})
	wg.Go(func() {
		<-start
		_, _, err := m.UploadWithOptions("file", strings.NewReader("uploaded"), UploadOptions{IfMatchSHA256: testSHA256("original")})
		results <- err
	})
	wg.Go(func() {
		<-start
		_, err := m.PatchFile(context.Background(), PatchFileRequest{Path: "file", OldText: "original", NewText: "patched", IfMatchSHA256: testSHA256("original")})
		results <- err
	})
	close(start)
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

type syntheticReader struct{ remaining int64 }

func (r *syntheticReader) Read(p []byte) (int, error) {
	if r.remaining == 0 {
		return 0, io.EOF
	}
	n := len(p)
	if int64(n) > r.remaining {
		n = int(r.remaining)
	}
	for i := range p[:n] {
		p[i] = 0x5a
	}
	r.remaining -= int64(n)
	return n, nil
}

func TestUploadStreamsMoreThan64MiB(t *testing.T) {
	const size = 70 << 20
	m, err := OpenLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer closeOwnedTestResource(t, m)
	n, err := m.Upload("large", &syntheticReader{remaining: size})
	if err != nil || n != size {
		t.Fatalf("70 MiB streaming upload = %d, %v", n, err)
	}
	entries, err := m.List(".")
	if err != nil || len(entries) != 1 || entries[0].Size != size {
		t.Fatalf("uploaded file entry = %+v, %v", entries, err)
	}
}
