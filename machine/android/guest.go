package android

import (
	"context"
	"encoding/base64"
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
	return b.execGuest(ctx, serial, argv, stdin, stdout, stderr, false)
}

// ExecGuestBinaryStdout executes a guest command while base64-transporting stdout
// so binary downloads remain 8-bit clean across Windows adb.exe shell -T CRLF translation.
func (b *Backend) ExecGuestBinaryStdout(ctx context.Context, serial string, argv []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	return b.execGuest(ctx, serial, argv, stdin, stdout, stderr, true)
}

func (b *Backend) execGuest(ctx context.Context, serial string, argv []string, stdin io.Reader, stdout, stderr io.Writer, binaryStdout bool) (int, error) {
	if err := validateSerial(serial); err != nil {
		return -1, err
	}
	command, err := posixJoin(argv)
	if err != nil {
		return -1, err
	}
	command, runStdin, runStdout, finish := prepareGuestPipes(command, stdin, stdout, binaryStdout)
	code, runErr := b.runner.Run(ctx, []string{"-s", serial, "shell", "-T", command}, runStdin, runStdout, stderr)
	if pipeErr := finish(); runErr == nil && code == 0 && pipeErr != nil {
		return -1, pipeErr
	}
	return code, runErr
}

func prepareGuestPipes(command string, stdin io.Reader, stdout io.Writer, binaryStdout bool) (string, io.Reader, io.Writer, func() error) {
	var finishStdin, finishStdout func() error
	runStdin, runStdout := stdin, stdout
	if stdin != nil {
		// Windows adb.exe shell -T strips CR (0x0d) from stdin, corrupting HTTP
		// chunked upload framing and binary payloads; tunnel stdin via base64.
		runStdin, finishStdin = wrapBase64Stdin(stdin)
		command = "base64 -d | " + command
	}
	if binaryStdout && stdout != nil {
		runStdout, finishStdout = wrapBase64Stdout(stdout)
		command += " | base64 -w 0"
	}
	if finishStdin != nil || finishStdout != nil {
		command = "set -o pipefail; " + command
	}
	return command, runStdin, runStdout, func() error {
		return finishGuestPipes(finishStdin, finishStdout)
	}
}

func finishGuestPipes(finishStdin, finishStdout func() error) error {
	var firstErr error
	if finishStdin != nil {
		if err := finishStdin(); err != nil && !errors.Is(err, io.ErrClosedPipe) {
			firstErr = err
		}
	}
	if finishStdout != nil {
		if err := finishStdout(); firstErr == nil && err != nil {
			firstErr = err
		}
	}
	return firstErr
}

func wrapBase64Stdin(stdin io.Reader) (io.Reader, func() error) {
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		enc := base64.NewEncoder(base64.StdEncoding, pw)
		_, copyErr := io.Copy(enc, stdin)
		if closeErr := enc.Close(); copyErr == nil {
			copyErr = closeErr
		}
		ignoreError(pw.CloseWithError(copyErr))
		done <- copyErr
	}()
	return pr, func() error {
		ignoreError(pr.Close())
		return <-done
	}
}

func wrapBase64Stdout(stdout io.Writer) (*io.PipeWriter, func() error) {
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		_, copyErr := io.Copy(stdout, base64.NewDecoder(base64.StdEncoding, pr))
		ignoreError(pr.CloseWithError(copyErr))
		done <- copyErr
	}()
	return pw, func() error {
		ignoreError(pw.Close())
		return <-done
	}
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
