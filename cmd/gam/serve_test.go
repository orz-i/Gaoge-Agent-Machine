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
	if err := os.WriteFile(p, []byte(token+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := readServiceToken(p)
	if err != nil || got != token {
		t.Fatalf("token file rejected: %v", err)
	}
	if err = os.Chmod(p, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err = readServiceToken(p); err == nil {
		t.Fatal("public token file accepted")
	}
}
func TestListenLoopback(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:0", "[::]:0", ":0", "localhost:0"} {
		ln, err := listenLoopback(addr)
		if err == nil {
			ln.Close()
			t.Fatalf("accepted disallowed listener %s", addr)
		}
	}
	ln, err := listenLoopback("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln.Close()
}
