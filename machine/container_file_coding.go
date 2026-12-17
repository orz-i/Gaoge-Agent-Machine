package machine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func decodeGuestCodingError(data []byte) error {
	var detail v1.Error
	if err := json.Unmarshal(data, &detail); err != nil || detail.Message == "" {
		return errors.New("guest coding file operation failed: " + string(data))
	}
	var kind error
	switch detail.Code {
	case "invalid_path":
		kind = ErrInvalidPath
	case "invalid_request":
		kind = ErrInvalidFileRequest
	case "conflict":
		kind = ErrConflict
	case "too_large":
		kind = ErrFileTooLarge
	case "not_found":
		kind = os.ErrNotExist
	case "timeout":
		kind = context.Canceled
	}
	return &codingFileError{kind, detail.Message}
}

func (g guestLayout) coding(ctx context.Context, run guestRunFunc, id, action, name string, req, response any) error {
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	var out bytes.Buffer
	if err := g.file(ctx, run, id, action, name, bytes.NewReader(data), &out); err != nil {
		return err
	}
	return json.Unmarshal(out.Bytes(), response)
}

func (g guestLayout) searchFiles(ctx context.Context, run guestRunFunc, id string, req SearchFilesRequest) (out SearchFilesResponse, err error) {
	req, _, err = normalizeSearch(req)
	if err != nil {
		return out, err
	}
	req.Path = filepath.ToSlash(req.Path)
	err = g.coding(ctx, run, id, "search-files", req.Path, req, &out)
	if out.Matches == nil {
		out.Matches = []SearchFileMatch{}
	}
	return out, err
}

func guestSearchFilesWith(ctx context.Context, run guestRunFunc, id string, req SearchFilesRequest) (SearchFilesResponse, error) {
	return defaultGuestLayout().searchFiles(ctx, run, id, req)
}

func (g guestLayout) patchFile(ctx context.Context, run guestRunFunc, id string, req PatchFileRequest) (out PatchFileResponse, err error) {
	name, err := validatePatch(req)
	if err != nil {
		return out, err
	}
	req.Path = filepath.ToSlash(name)
	err = g.coding(ctx, run, id, "patch-file", req.Path, req, &out)
	return out, err
}

func guestPatchFileWith(ctx context.Context, run guestRunFunc, id string, req PatchFileRequest) (PatchFileResponse, error) {
	return defaultGuestLayout().patchFile(ctx, run, id, req)
}
