package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/orz-i/Gaoge-Agent-Machine/workbench/internal/candidate"
)

func TestStageAndVerifyPortableCandidate(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "gam-windows-amd64.exe")
	data := []byte("immutable candidate bytes")
	if err := os.WriteFile(src, data, 0o600); err != nil {
		t.Fatal(err)
	}
	asset := candidate.Asset{Name: filepath.Base(src), SHA256: fmt.Sprintf("%x", sha256.Sum256(data))}
	dst := filepath.Join(dir, "bundle", "gam.exe")
	if err := stageVerified(src, dst, "wrong"); err == nil {
		t.Fatal("invalid digest accepted")
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatalf("invalid candidate was staged: %v", err)
	}
	if err := stageVerified(src, dst, asset.SHA256); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("staging changed candidate: %v", err)
	}
	manifest := []byte("verified manifest")
	if err := os.WriteFile(filepath.Join(dir, "bundle", "BUNDLE.json"), manifest, 0o600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(dir, "bundle.zip")
	if err := writeZIP(filepath.Dir(dst), archive); err != nil {
		t.Fatal(err)
	}
	if err := verifyZIP(archive, asset, manifest); err != nil {
		t.Fatal(err)
	}
	if err := verifyZIP(archive, asset, []byte("another manifest")); err == nil {
		t.Fatal("accepted different archived manifest")
	}
	asset.SHA256 = "wrong"
	if err := verifyZIP(archive, asset, manifest); err == nil {
		t.Fatal("accepted different archived executable")
	}
}
