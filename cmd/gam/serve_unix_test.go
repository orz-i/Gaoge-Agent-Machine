//go:build darwin || linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServiceTokenFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "token")
	token := strings.Repeat("a", 64)
	if err := os.WriteFile(p, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := readServiceToken(p)
	if err != nil || got != token {
		t.Fatalf("token file rejected: %v", err)
	}
	if err = os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err = readServiceToken(p); err == nil {
		t.Fatal("public token file accepted")
	}
}
