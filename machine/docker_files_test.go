package machine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func TestDockerGuestFiles(t *testing.T) {
	image := os.Getenv("GAM_DOCKER_GUEST_IMAGE")
	if image == "" {
		t.Skip("set GAM_DOCKER_GUEST_IMAGE to test the GAM guest image")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	d, err := OpenDocker(os.Getenv("GAM_DOCKER_HOST"))
	if err != nil {
		t.Fatal(err)
	}
	defer closeDockerTest(t, d)
	ws, err := d.CreateWorkspace(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := d.RemoveWorkspace(c, ws); err != nil {
			t.Error(err)
		}
	}()
	m, err := d.Create(ctx, ContainerConfig{Image: image, Workspace: ws})
	if m.ID != "" {
		defer func() {
			c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := d.Stop(c, m.ID); err != nil {
				t.Error(err)
			}
			if err := d.Remove(c, m.ID); err != nil {
				t.Error(err)
			}
		}()
	}
	if err != nil {
		t.Fatal(err)
	}
	if err = d.Start(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	if err = d.MkdirAll(ctx, m.ID, "docs"); err != nil {
		t.Fatal(err)
	}
	if n, err := d.Upload(ctx, m.ID, "docs/example", strings.NewReader("hello guest")); err != nil || n != 11 {
		t.Fatalf("upload: %d %v", n, err)
	}
	var out bytes.Buffer
	if n, err := d.Download(ctx, m.ID, "docs/example", &out); err != nil || n != 11 || out.String() != "hello guest" {
		t.Fatalf("download: %d %q %v", n, out.String(), err)
	}
	entries, err := d.List(ctx, m.ID, "docs")
	if err != nil || len(entries) != 1 || entries[0].Name != "example" || entries[0].Size != 11 {
		t.Fatalf("list: %+v %v", entries, err)
	}
	search, err := d.SearchFiles(ctx, m.ID, SearchFilesRequest{Query: "HELLO", IgnoreCase: true, Path: "docs", Glob: "example"})
	if err != nil || len(search.Matches) != 1 || search.Matches[0].Path != "docs/example" {
		t.Fatalf("search: %+v %v", search, err)
	}
	if _, err := d.PatchFile(ctx, m.ID, PatchFileRequest{Path: "docs/example", OldText: "l", NewText: "L"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("ambiguous patch: %v", err)
	}
	patch, err := d.PatchFile(ctx, m.ID, PatchFileRequest{Path: "docs/example", OldText: "hello", NewText: "HELLO"})
	if err != nil || patch.Replacements != 1 || patch.Bytes != 11 {
		t.Fatalf("patch: %+v %v", patch, err)
	}
	if _, err := d.PatchFile(ctx, m.ID, PatchFileRequest{Path: "docs/example", OldText: "HELLO", NewText: "hello"}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Upload(ctx, m.ID, "docs/example", io.MultiReader(strings.NewReader("partial"), failedReader{})); err == nil {
		t.Fatal("failed source accepted")
	}
	out.Reset()
	if _, err := d.Download(ctx, m.ID, "docs/example", &out); err != nil || out.String() != "hello guest" {
		t.Fatalf("old file: %q %v", out.String(), err)
	}
	result, err := d.Run(ctx, m.ID, Command{Args: []string{"/bin/sh", "-c", "printf external > /tmp/gam-file-test; ln -s /tmp/gam-file-test docs/link"}}, Streams{})
	if err != nil || result.ExitCode == nil || *result.ExitCode != 0 {
		t.Fatalf("prepare symlink: %+v %v", result, err)
	}
	if _, err := d.Download(ctx, m.ID, "docs/link", io.Discard); err == nil {
		t.Fatal("outside-workspace read accepted")
	}
	if _, err := d.Upload(ctx, m.ID, "../file", strings.NewReader("invalid")); err == nil {
		t.Fatal("invalid path accepted")
	}
	if err := d.RemoveFile(ctx, m.ID, "docs/link"); err != nil {
		t.Fatal(err)
	}
	if err := d.RemoveFile(ctx, m.ID, "docs/example"); err != nil {
		t.Fatal(err)
	}
	entries, err = d.List(ctx, m.ID, "docs")
	if err != nil || len(entries) != 0 {
		t.Fatalf("cleanup: %+v %v", entries, err)
	}
}
