package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func TestGuestCheckedUpload(t *testing.T) {
	t.Parallel()
	hash := func(data string) string {
		digest := sha256.Sum256([]byte(data))
		return hex.EncodeToString(digest[:])
	}
	for _, tc := range []struct {
		name, path, match, code string
	}{
		{"unchecked", "file", "", ""},
		{"matching", "file", strings.ToUpper(hash("old")), ""},
		{"mismatch", "file", hash("stale"), "conflict"},
		{"missing", "missing", hash("old"), "conflict"},
		{"invalid", "file", "bad", "invalid_request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "file"), []byte("old"), 0o600); err != nil {
				t.Fatal(err)
			}
			var out, stderr bytes.Buffer
			// Exercise framing as used by both container runtimes.
			args := []string{"write", "--workspace", dir, "--chunked", "--result-json", "--if-match-sha256", tc.match, "--", tc.path}
			err := run(context.Background(), args, strings.NewReader("3\r\nnew\r\n0\r\n\r\n"), &out, &stderr)
			if tc.code == "" {
				var transfer v1.Transfer
				if err != nil || json.Unmarshal(out.Bytes(), &transfer) != nil || transfer.Bytes != 3 || transfer.SHA256 != hash("new") {
					t.Fatalf("upload: %s, %v, %s", out.String(), err, stderr.String())
				}
			} else {
				var status exitStatus
				var detail v1.Error
				if !errors.As(err, &status) || status != 1 || json.Unmarshal(stderr.Bytes(), &detail) != nil || detail.Code != tc.code {
					t.Fatalf("upload error: %v, %s", err, stderr.String())
				}
				data, readErr := os.ReadFile(filepath.Join(dir, "file"))
				if readErr != nil || string(data) != "old" {
					t.Fatalf("conflict changed file: %q, %v", data, readErr)
				}
			}
		})
	}
}

func TestGuestLegacyUploadHasNoOutput(t *testing.T) {
	t.Parallel()
	var out, stderr bytes.Buffer
	if err := run(context.Background(), []string{"write", "--workspace", t.TempDir(), "--", "file"}, strings.NewReader("data"), &out, &stderr); err != nil || out.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("legacy upload output: %q, %q, %v", out.String(), stderr.String(), err)
	}
}
