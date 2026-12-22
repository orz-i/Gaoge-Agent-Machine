package connectstate

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

func TestValidateLocalAddress(t *testing.T) {
	for _, address := range []string{"127.0.0.1:0", "127.0.0.1:8787", "[::1]:0", "[::ffff:127.0.0.1]:1234"} {
		if err := ValidateLocalAddress(address); err != nil {
			t.Errorf("ValidateLocalAddress(%q): %v", address, err)
		}
	}
	for _, address := range []string{"localhost:0", "0.0.0.0:0", "192.0.2.1:1", ":0", "127.0.0.1:http", "127.0.0.1:65536", "[fe80::1%lo]:0"} {
		if err := ValidateLocalAddress(address); err == nil {
			t.Errorf("ValidateLocalAddress(%q) accepted non-loopback address", address)
		}
	}
}

func TestRuntimePersistsPrivateDiscoveryWithoutTunnelSecretAndRestarts(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := platform.MkdirAllPrivate(dir); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("ab", 32)
	runtime := New(dir)
	if err := runtime.Start(token); err != nil {
		t.Fatal(err)
	}
	if err := runtime.SetLocalAPI("127.0.0.1:43210"); err != nil {
		t.Fatal(err)
	}
	if err := runtime.SetTunnelState(v1.TunnelConnected); err != nil {
		t.Fatal(err)
	}
	if err := runtime.Close(); err != nil {
		t.Fatal(err)
	}
	status, err := LoadRuntime(dir)
	if err != nil {
		t.Fatal(err)
	}
	if status.ProcessRunning || status.LocalAPI.Listening || status.TunnelState != v1.TunnelStopped || status.LocalAPI.Address != "127.0.0.1:43210" {
		t.Fatalf("stopped discovery status = %+v", status)
	}
	data, err := os.ReadFile(filepath.Join(dir, ManagementFile))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), token) || strings.Contains(string(data), "tunnel-secret") {
		t.Fatal("discovery metadata contains a credential")
	}
	file, err := os.Open(filepath.Join(dir, ManagementFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := platform.CheckPrivateFile(file); err != nil {
		t.Error("discovery metadata is not private: ", err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadToken(dir); err != nil || got != token {
		t.Fatalf("persistent local credential = %q, %v", got, err)
	}
	restarted := New(dir)
	if err := restarted.Start(token); err != nil {
		t.Fatal("restart did not reuse local credential: ", err)
	}
	if err := restarted.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeDirectoryLockPreventsTwoInstances(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := platform.MkdirAllPrivate(dir); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("c", 64)
	first, second := New(dir), New(dir)
	if err := first.Start(token); err != nil {
		t.Fatal(err)
	}
	defer first.Close() //nolint:errcheck // Test cleanup after the lock assertion.
	if err := second.Start(token); err == nil {
		t.Fatal("second connect runtime acquired the state lock")
	} else if errors.Is(err, os.ErrNotExist) {
		t.Fatalf("second runtime failed for an unrelated reason: %v", err)
	}
}

func TestRuntimeRejectsIncompatibleMetadataBeforeWriting(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "gam")
	path := filepath.Join(dir, ManagementFile)
	for _, raw := range []string{`{}`, `{"operation_revision":1}`, `{"operation_revision":3}`, `{"operation_revision":2}`} {
		if err := platform.WritePrivateFile(path, []byte(raw)); err != nil {
			t.Fatal(err)
		}
		if err := New(dir).Start(strings.Repeat("a", 64)); err == nil {
			t.Fatalf("accepted %q", raw)
		}
		got, err := platform.ReadPrivateFile(path)
		if err != nil || string(got) != raw {
			t.Fatalf("preserve previous status: %s, %v", got, err)
		}
		if _, err = LoadToken(dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected credential: %v", err)
		}
	}
}
