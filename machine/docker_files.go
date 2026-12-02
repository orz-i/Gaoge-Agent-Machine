package machine

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
)

// Workspace file operations reuse the GAM guest CLI in a GAM-compatible image.
// That CLI applies the same os.Root confinement and atomic upload contract as
// the native backend. Docker itself never resolves a user-supplied host path.
const guestCLI = "/usr/local/bin/gam"

func (d *Docker) guestFile(ctx context.Context, id, action, name string, stdin io.Reader, stdout io.Writer) error {
	if _, err := localPath(name); err != nil {
		return err
	}
	var stderr bytes.Buffer
	result, err := d.Run(ctx, id, Command{Args: []string{guestCLI, action, "--workspace", dockerWorkspacePath, "--", name}},
		Streams{Stdin: stdin, Stdout: stdout, Stderr: &stderr})
	if err != nil {
		return err
	}
	if result.ExitCode == nil {
		return ErrOutcomeUnknown
	}
	if *result.ExitCode != 0 {
		return fmt.Errorf("guest %s exited %d: %s", action, *result.ExitCode, stderr.String())
	}
	return nil
}

func (d *Docker) List(ctx context.Context, id, name string) ([]Entry, error) {
	var out bytes.Buffer
	if err := d.guestFile(ctx, id, "ls", name, nil, &out); err != nil {
		return nil, err
	}
	var entries []Entry
	if err := json.Unmarshal(out.Bytes(), &entries); err != nil {
		return nil, fmt.Errorf("decode guest file list: %w", err)
	}
	return entries, nil
}

func (d *Docker) MkdirAll(ctx context.Context, id, name string) error {
	return d.guestFile(ctx, id, "mkdir", name, nil, nil)
}

func (d *Docker) RemoveFile(ctx context.Context, id, name string) error {
	return d.guestFile(ctx, id, "rm", name, nil, nil)
}

type (
	byteCounter    struct{ n int64 }
	countingReader struct {
		io.Reader
		count *byteCounter
	}
)

func (r countingReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	r.count.n += int64(n)
	return n, err
}

type countingWriter struct {
	io.Writer
	count *byteCounter
}

func (w countingWriter) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	w.count.n += int64(n)
	return n, err
}

// Upload bounds the source before dispatch; successful guest execution
// publishes it atomically. The count is the number of bytes consumed, not
// evidence of publication when the outcome is unknown.
func (d *Docker) Upload(ctx context.Context, id, name string, src io.Reader) (int64, error) {
	count := new(byteCounter)
	err := d.guestFile(ctx, id, "write", name, countingReader{src, count}, nil)
	return count.n, err
}

func (d *Docker) Download(ctx context.Context, id, name string, dst io.Writer) (int64, error) {
	count := new(byteCounter)
	err := d.guestFile(ctx, id, "read", name, nil, countingWriter{dst, count})
	return count.n, err
}
