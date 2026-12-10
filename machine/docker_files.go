package machine

import (
	"context"
	"io"
)

// Workspace file operations reuse the GAM guest CLI in a GAM-compatible image.
// That CLI applies the same os.Root confinement and atomic upload contract as
// the native backend. Docker itself never resolves a user-supplied host path.
const guestCLI = "/usr/local/bin/gam"

func (d *Docker) guestFile(ctx context.Context, id, action, name string, stdin io.Reader, stdout io.Writer) error {
	return guestFileWith(ctx, d.Run, id, action, name, stdin, stdout)
}

func (d *Docker) List(ctx context.Context, id, name string) ([]Entry, error) {
	return guestListWith(ctx, d.Run, id, name)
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
	return d.UploadWithLimit(ctx, id, name, src, MaxUploadBytes)
}

// UploadWithLimit streams an upload with the same bound on host and guest.
func (d *Docker) UploadWithLimit(ctx context.Context, id, name string, src io.Reader, limit int64) (int64, error) {
	return guestUploadWithLimit(ctx, d.runGuest, id, name, src, limit)
}

// UploadWithOptions adds a guest-side content precondition and published digest.
func (d *Docker) UploadWithOptions(ctx context.Context, id, name string, src io.Reader, opts UploadOptions) (int64, string, error) {
	return guestUploadWithOptions(ctx, d.runGuest, id, name, src, opts)
}

func (d *Docker) Download(ctx context.Context, id, name string, dst io.Writer) (int64, error) {
	return guestDownloadWith(ctx, d.Run, id, name, dst)
}

func (d *Docker) SearchFiles(ctx context.Context, id string, req SearchFilesRequest) (SearchFilesResponse, error) {
	return guestSearchFilesWith(ctx, d.runGuest, id, req)
}

func (d *Docker) PatchFile(ctx context.Context, id string, req PatchFileRequest) (PatchFileResponse, error) {
	return guestPatchFileWith(ctx, d.runGuest, id, req)
}
