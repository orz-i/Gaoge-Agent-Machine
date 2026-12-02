package client

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewRemoteRejectsNonPrivateTLSKey(t *testing.T) {
	key := filepath.Join(t.TempDir(), "client.key")
	if err := os.WriteFile(key, []byte("not a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	makeNonPrivateTLSKey(t, key)
	_, err := NewRemote("https://127.0.0.1:8787", "token", RemoteTLS{
		ServerCAFile:    "unused-ca.pem",
		CertificateFile: "unused-cert.pem",
		PrivateKeyFile:  key,
	})
	if err == nil || !strings.Contains(err.Error(), "TLS private key file must be private") {
		t.Fatalf("non-private key: %v", err)
	}
	if errors.Is(err, os.ErrNotExist) {
		t.Fatalf("key privacy was checked after another TLS file: %v", err)
	}
}
