package machine

import (
	"context"
	"io"
)

func (w *WSLC) List(ctx context.Context, id, name string) ([]Entry, error) {
	return guestListWith(ctx, w.Run, id, name)
}

func (w *WSLC) MkdirAll(ctx context.Context, id, name string) error {
	return guestFileWith(ctx, w.Run, id, "mkdir", name, nil, nil)
}

func (w *WSLC) RemoveFile(ctx context.Context, id, name string) error {
	return guestFileWith(ctx, w.Run, id, "rm", name, nil, nil)
}

func (w *WSLC) Upload(ctx context.Context, id, name string, src io.Reader) (int64, error) {
	return w.UploadWithLimit(ctx, id, name, src, MaxUploadBytes)
}

// UploadWithLimit streams an upload with the same bound on host and guest.
func (w *WSLC) UploadWithLimit(ctx context.Context, id, name string, src io.Reader, limit int64) (int64, error) {
	return guestUploadWithLimit(ctx, w.runGuest, id, name, src, limit)
}

// UploadWithOptions adds a guest-side content precondition and published digest.
func (w *WSLC) UploadWithOptions(ctx context.Context, id, name string, src io.Reader, opts UploadOptions) (int64, string, error) {
	return guestUploadWithOptions(ctx, w.runGuest, id, name, src, opts)
}

func (w *WSLC) Download(ctx context.Context, id, name string, dst io.Writer) (int64, error) {
	return guestDownloadWith(ctx, w.Run, id, name, dst)
}

func (w *WSLC) SearchFiles(ctx context.Context, id string, req SearchFilesRequest) (SearchFilesResponse, error) {
	return guestSearchFilesWith(ctx, w.runGuest, id, req)
}

func (w *WSLC) PatchFile(ctx context.Context, id string, req PatchFileRequest) (PatchFileResponse, error) {
	return guestPatchFileWith(ctx, w.runGuest, id, req)
}
