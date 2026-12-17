package android

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	GuestWorkspacePath = "/data/local/tmp/gam-workspace"
	GuestStateDirPath  = "/data/local/tmp/gam-state"
)

func posixQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func posixJoin(argv []string) (string, error) {
	if len(argv) == 0 {
		return "", errors.New("command argv is required")
	}
	for _, arg := range argv {
		if strings.ContainsRune(arg, 0) {
			return "", errors.New("command argument contains NUL")
		}
	}
	quoted := make([]string, len(argv))
	for i, arg := range argv {
		quoted[i] = posixQuote(arg)
	}
	return strings.Join(quoted, " "), nil
}

func (b *Backend) resolveGuestBinary(arch string) (string, error) {
	if arch != "arm64" && arch != "amd64" {
		return "", fmt.Errorf("unsupported Android guest architecture %q: %w", arch, os.ErrNotExist)
	}
	if path := b.guestBinaries[arch]; path != "" {
		return path, nil
	}
	if b.guestDir == "" {
		return "", fmt.Errorf("android guest binary for %s: %w", arch, os.ErrNotExist)
	}
	return filepath.Join(b.guestDir, "gam-linux-"+arch), nil
}

func (b *Backend) GuestSHA256(arch string) (string, error) {
	path, err := b.resolveGuestBinary(arch)
	if err != nil {
		return "", err
	}
	return hashRegularFile(path, "Android guest binary", 128<<20)
}

func (b *Backend) EnsureGuest(ctx context.Context, serial, arch string) (remotePath, sha string, err error) {
	if err := validateSerial(serial); err != nil {
		return "", "", err
	}
	localPath, err := b.resolveGuestBinary(arch)
	if err != nil {
		return "", "", err
	}
	sha, err = b.GuestSHA256(arch)
	if err != nil {
		return "", "", err
	}
	remotePath, err = remotePrefixedPath("/data/local/tmp/gam-guest-", "", sha)
	if err != nil {
		return "", "", err
	}
	var stderr strings.Builder
	if err := b.run(ctx, []string{
		"-s", serial, "shell",
		"mkdir -p " + GuestWorkspacePath + " " + GuestStateDirPath +
			" && chmod 0700 " + GuestWorkspacePath + " " + GuestStateDirPath,
	}, io.Discard, &stderr); err != nil {
		return "", "", fmt.Errorf("prepare Android guest directories: %w", err)
	}
	if err := b.ensureRemoteFile(ctx, serial, localPath, remotePath, "0500", "Android guest binary", sha); err != nil {
		return "", "", err
	}
	return remotePath, sha, nil
}

func (b *Backend) ExecGuest(ctx context.Context, serial string, argv []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if err := validateSerial(serial); err != nil {
		return -1, err
	}
	joined, err := posixJoin(argv)
	if err != nil {
		return -1, err
	}
	return b.runner.Run(ctx, []string{"-s", serial, "shell", "-T", joined}, stdin, stdout, stderr)
}

func (b *Backend) StartGuestInteractive(ctx context.Context, serial string, argv []string) (Process, error) {
	if err := validateSerial(serial); err != nil {
		return nil, err
	}
	joined, err := posixJoin(argv)
	if err != nil {
		return nil, err
	}
	return b.runner.Start(ctx, []string{"-s", serial, "shell", "-T", joined})
}
