package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

func contentSHA256(data string) string {
	digest := sha256.Sum256([]byte(data))
	return hex.EncodeToString(digest[:])
}

func (b *codingContainerBackend) UploadWithOptions(_ context.Context, _ string, name string, src io.Reader, opts machine.UploadOptions) (int64, string, error) {
	return b.local.UploadWithOptions(name, src, opts)
}

func (b *codingContainerBackend) UploadWithLimit(_ context.Context, _ string, name string, src io.Reader, limit int64) (int64, error) {
	return b.local.UploadWithLimit(name, src, limit)
}

func TestUploadSHA256HTTP(t *testing.T) {
	t.Parallel()
	for _, backend := range []string{"local", "docker", "wslc"} {
		t.Run(backend, func(t *testing.T) {
			s := newLocalTestServer(t)
			mid := "local"
			if backend != "local" {
				mid = strings.Repeat("a", 64)
				s.docker = &codingContainerBackend{backend: backend, local: s.local}
			}
			for _, tc := range []struct {
				name, path, hash string
				query            bool
				status           int
				code             string
			}{
				{"unchecked", "file", "", false, 200, ""},
				{"header match", "file", strings.ToUpper(contentSHA256("original")), false, 200, ""},
				{"query match", "file", contentSHA256("original"), true, 200, ""},
				{"header mismatch", "file", contentSHA256("stale"), false, 409, "conflict"},
				{"query mismatch", "file", contentSHA256("stale"), true, 409, "conflict"},
				{"missing file", "missing", contentSHA256("original"), false, 409, "conflict"},
				{"invalid hex", "file", strings.Repeat("z", 64), false, 400, "invalid_request"},
				{"short query hex", "file", "abc", true, 400, "invalid_request"},
			} {
				t.Run(tc.name, func(t *testing.T) {
					if _, err := s.local.Upload("file", strings.NewReader("original")); err != nil {
						t.Fatal(err)
					}
					values := url.Values{"path": {tc.path}}
					if tc.query {
						values.Set("if_match_sha256", tc.hash)
					}
					r := httptest.NewRequest(http.MethodPut, "/v1/machines/"+mid+"/file?"+values.Encode(), strings.NewReader("new"))
					r.Header.Set("Authorization", "Bearer "+strings.Repeat("t", 32))
					if !tc.query {
						r.Header.Set("If-Match-SHA256", tc.hash)
					}
					w := httptest.NewRecorder()
					s.ServeHTTP(w, r)
					if w.Code != tc.status {
						t.Fatalf("HTTP %d: %s; want %d", w.Code, w.Body.String(), tc.status)
					}
					want := "original"
					if tc.code == "" {
						want = "new"
						var transfer v1.Transfer
						if err := json.Unmarshal(w.Body.Bytes(), &transfer); err != nil || transfer.Bytes != 3 || transfer.SHA256 != contentSHA256("new") {
							t.Fatalf("transfer: %+v, %v", transfer, err)
						}
					} else {
						var detail v1.Error
						if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil || detail.Code != tc.code {
							t.Fatalf("error: %+v, %v", detail, err)
						}
					}
					var content bytes.Buffer
					if _, err := s.local.Download("file", &content); err != nil || content.String() != want {
						t.Fatalf("content: %q, %v", content.String(), err)
					}
				})
			}
		})
	}
}

func TestFileSHA256HTTPClient(t *testing.T) {
	t.Parallel()
	s := newLocalTestServer(t)
	httpServer := httptest.NewServer(s)
	defer httpServer.Close()
	c, err := client.New(httpServer.URL, strings.Repeat("t", 32))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	ctx := context.Background()
	const name = "file #%.txt"
	n, original, err := c.UploadChecked(ctx, "local", name, strings.NewReader("old"), "")
	if err != nil || n != 3 || original != contentSHA256("old") {
		t.Fatalf("initial upload: %d, %q, %v", n, original, err)
	}
	patch, err := c.PatchFile(ctx, "local", v1.PatchFileRequest{Path: name, OldText: "old", NewText: "patched", IfMatchSHA256: strings.ToUpper(original)})
	if err != nil || patch.SHA256 != contentSHA256("patched") {
		t.Fatalf("checked patch: %+v, %v", patch, err)
	}
	_, _, err = c.UploadChecked(ctx, "local", name, strings.NewReader("new"), original)
	assertFileAPIError(t, err, 409, "conflict")
	_, err = c.PatchFile(ctx, "local", v1.PatchFileRequest{Path: name, OldText: "patched", NewText: "bad", IfMatchSHA256: original})
	assertFileAPIError(t, err, 409, "conflict")
	_, err = c.PatchFile(ctx, "local", v1.PatchFileRequest{Path: name, OldText: "patched", IfMatchSHA256: strings.Repeat("x", 64)})
	assertFileAPIError(t, err, 400, "invalid_request")
	_, _, err = c.UploadChecked(ctx, "local", name, strings.NewReader("bad"), "invalid")
	assertFileAPIError(t, err, 400, "invalid_request")
	n, digest, err := c.UploadChecked(ctx, "local", name, strings.NewReader("new"), patch.SHA256)
	if err != nil || n != 3 || digest != contentSHA256("new") {
		t.Fatalf("checked upload: %d, %q, %v", n, digest, err)
	}
}

func assertFileAPIError(t *testing.T, err error, status int, code string) {
	t.Helper()
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != status || apiErr.Detail.Code != code {
		t.Fatalf("API error: %v; want %d %s", err, status, code)
	}
}
