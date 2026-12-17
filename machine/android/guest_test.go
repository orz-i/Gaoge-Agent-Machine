package android

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestPosixJoinQuotesArgumentsAndRejectsNUL(t *testing.T) {
	got, err := posixJoin([]string{"gam", "a b", "it's"})
	if err != nil {
		t.Fatal(err)
	}
	want := "'gam' 'a b' 'it'\\''s'"
	if got != want {
		t.Fatalf("posixJoin = %q, want %q", got, want)
	}
	if _, err := posixJoin(nil); err == nil {
		t.Fatal("posixJoin accepted empty argv")
	}
	if _, err := posixJoin([]string{"gam", "bad\x00arg"}); err == nil {
		t.Fatal("posixJoin accepted an argument containing NUL")
	}
}

func TestGuestSHA256ResolvesConfiguredAndDefaultPaths(t *testing.T) {
	t.Parallel()
	configured := filepath.Join(t.TempDir(), "custom-guest")
	if err := os.WriteFile(configured, []byte("arm guest"), 0o600); err != nil {
		t.Fatal(err)
	}
	guestDir := t.TempDir()
	defaultPath := filepath.Join(guestDir, "gam-linux-amd64")
	if err := os.WriteFile(defaultPath, []byte("x86 guest"), 0o600); err != nil {
		t.Fatal(err)
	}
	binaries := map[string]string{"arm64": configured}
	backend, err := Open(Options{
		AgentJAR: writeTempJAR(t, []byte("jar")), GuestDir: guestDir,
		GuestBinaries: binaries, Runner: &stubRunner{},
	})
	if err != nil {
		t.Fatal(err)
	}
	binaries["arm64"] = defaultPath

	for _, tc := range []struct {
		arch string
		path string
	}{
		{arch: "arm64", path: configured},
		{arch: "amd64", path: defaultPath},
	} {
		got, err := backend.GuestSHA256(tc.arch)
		if err != nil {
			t.Fatalf("GuestSHA256(%s): %v", tc.arch, err)
		}
		content, err := os.ReadFile(tc.path)
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(content)
		if want := "sha256:" + hex.EncodeToString(digest[:]); got != want {
			t.Errorf("GuestSHA256(%s) = %q, want %q", tc.arch, got, want)
		}
	}
	if _, err := backend.GuestSHA256("x86"); !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("unsupported architecture error = %v", err)
	}
}

func TestEnsureGuestPushesVerifiesAndReusesBinary(t *testing.T) {
	t.Parallel()
	binaryPath := filepath.Join(t.TempDir(), "gam-linux-arm64")
	content := []byte("android guest executable")
	if err := os.WriteFile(binaryPath, content, 0o700); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(content)
	sha := "sha256:" + hex.EncodeToString(digest[:])
	expectedRemote := "/data/local/tmp/gam-guest-" + hex.EncodeToString(digest[:])[:16]
	remoteHash := ""
	pushCount, chmodCount, directoryCount := 0, 0, 0
	runner := &stubRunner{run: func(_ context.Context, args []string, stdout, _ io.Writer) (int, error) {
		switch {
		case len(args) == 4 && args[2] == "shell" && strings.HasPrefix(args[3], "mkdir -p "):
			directoryCount++
			want := "mkdir -p " + GuestWorkspacePath + " " + GuestStateDirPath +
				" && chmod 0700 " + GuestWorkspacePath + " " + GuestStateDirPath
			if args[3] != want {
				t.Fatalf("directory setup = %q, want %q", args[3], want)
			}
			return 0, nil
		case len(args) == 5 && args[2] == "shell" && args[3] == "sha256sum":
			if remoteHash == "" {
				return 1, nil
			}
			writeString(stdout, remoteHash+"  "+args[4]+"\n")
			return 0, nil
		case len(args) == 5 && args[2] == "push":
			pushCount++
			if args[3] != binaryPath || args[4] != expectedRemote {
				t.Fatalf("push args = %v", args)
			}
			remoteHash = hex.EncodeToString(digest[:])
			return 0, nil
		case len(args) == 6 && args[2] == "shell" && args[3] == "chmod":
			chmodCount++
			if args[4] != "0500" || args[5] != expectedRemote {
				t.Fatalf("chmod args = %v", args)
			}
			return 0, nil
		default:
			t.Fatalf("unexpected adb args: %v", args)
			return 1, nil
		}
	}}
	backend, err := Open(Options{
		AgentJAR:      writeTempJAR(t, []byte("jar")),
		GuestBinaries: map[string]string{"arm64": binaryPath},
		Runner:        runner,
	})
	if err != nil {
		t.Fatal(err)
	}

	for range 2 {
		remote, gotSHA, err := backend.EnsureGuest(t.Context(), "SER001", "arm64")
		if err != nil || remote != expectedRemote || gotSHA != sha {
			t.Fatalf("EnsureGuest = %q, %q, %v", remote, gotSHA, err)
		}
	}
	if pushCount != 1 || chmodCount != 1 || directoryCount != 2 {
		t.Fatalf("EnsureGuest calls: push=%d chmod=%d mkdir=%d", pushCount, chmodCount, directoryCount)
	}
	if len(runner.calls) == 0 ||
		!slices.Equal(runner.calls[0], []string{
			"-s", "SER001", "shell",
			"mkdir -p " + GuestWorkspacePath + " " + GuestStateDirPath +
				" && chmod 0700 " + GuestWorkspacePath + " " + GuestStateDirPath,
		}) {
		t.Fatalf("guest directories were not prepared: %v", runner.calls)
	}
	if _, _, err := backend.EnsureGuest(t.Context(), "-bad", "arm64"); err == nil {
		t.Fatal("EnsureGuest accepted an invalid serial")
	}
}
