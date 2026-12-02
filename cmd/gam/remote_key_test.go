package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadRemoteTLSRejectsNonPrivateKey(t *testing.T) {
	key := filepath.Join(t.TempDir(), "server.key")
	if err := os.WriteFile(key, []byte("not a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	makeNonPrivateServerTLSKey(t, key)
	_, err := loadRemoteTLS("unused-cert.pem", key, "unused-ca.pem")
	if err == nil || !strings.Contains(err.Error(), "TLS private key file must be private") {
		t.Fatalf("non-private key: %v", err)
	}
}
