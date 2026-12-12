package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

type faultResponseWriter struct {
	header      http.Header
	body        bytes.Buffer
	statuses    []int
	writes      int
	flushes     int
	deadlines   []time.Time
	writeErr    error
	flushErr    error
	deadlineErr error
}

func (w *faultResponseWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *faultResponseWriter) WriteHeader(status int) {
	w.statuses = append(w.statuses, status)
}

func (w *faultResponseWriter) Write(data []byte) (int, error) {
	if len(w.statuses) == 0 {
		w.WriteHeader(http.StatusOK)
	}
	w.writes++
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	return w.body.Write(data)
}

func (w *faultResponseWriter) FlushError() error {
	w.flushes++
	return w.flushErr
}

func (w *faultResponseWriter) SetWriteDeadline(deadline time.Time) error {
	w.deadlines = append(w.deadlines, deadline)
	return w.deadlineErr
}

func closeServerTestResource(t *testing.T, resource io.Closer) {
	t.Helper()
	if err := resource.Close(); err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, os.ErrClosed) {
		t.Errorf("close test resource: %v", err)
	}
}

func newLocalTestServer(t *testing.T) *Server {
	return newLocalTestServerWithUploadLimit(t, 0)
}

func newLocalTestServerWithUploadLimit(t *testing.T, maxUploadBytes int64) *Server {
	t.Helper()
	worker, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(t.TempDir(), "state")
	if err := platform.MkdirAllPrivate(stateDir); err != nil {
		t.Fatal(err)
	}
	s, err := New(Config{Token: strings.Repeat("t", 32), Workspace: t.TempDir(), StateDir: stateDir, WorkerPath: worker, MaxUploadBytes: maxUploadBytes})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeServerTestResource(t, s) })
	return s
}

func TestUploadUsesConfiguredLimit(t *testing.T) {
	s := newLocalTestServerWithUploadLimit(t, 5)
	for _, tc := range []struct {
		name   string
		body   string
		status int
		code   string
	}{
		{name: "at limit", body: "12345", status: http.StatusOK},
		{name: "over limit", body: "123456", status: http.StatusRequestEntityTooLarge, code: "too_large"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPut, "/v1/machines/local/file?path=upload", strings.NewReader(tc.body))
			req.Header.Set("Authorization", "Bearer "+strings.Repeat("t", 32))
			w := httptest.NewRecorder()
			s.ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("upload status %d, want %d: %s", w.Code, tc.status, w.Body.String())
			}
			if tc.code != "" {
				var response struct {
					Code string `json:"code"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || response.Code != tc.code {
					t.Fatalf("upload error response = %s, %v", w.Body.String(), err)
				}
			}
		})
	}
	if s.maxUploadBytes != 5 {
		t.Fatalf("configured upload limit = %d, want 5", s.maxUploadBytes)
	}
}

func TestUploadDefaultLimit(t *testing.T) {
	s := newLocalTestServer(t)
	if s.maxUploadBytes != machine.MaxUploadBytes {
		t.Fatalf("default upload limit = %d, want %d", s.maxUploadBytes, machine.MaxUploadBytes)
	}
}

func TestJSONResponseFailureDoesNotWriteAnotherResponse(t *testing.T) {
	for _, tc := range []struct {
		name     string
		value    any
		writeErr error
		writes   int
	}{
		{name: "encoding", value: make(chan int)},
		{name: "disconnected writer", value: map[string]string{"status": "ok"}, writeErr: io.ErrClosedPipe, writes: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := &faultResponseWriter{writeErr: tc.writeErr}
			jsonResponse(w, http.StatusCreated, tc.value)
			if len(w.statuses) != 1 || w.statuses[0] != http.StatusCreated || w.writes != tc.writes {
				t.Fatalf("response rewritten after failure: statuses=%v writes=%d", w.statuses, w.writes)
			}
		})
	}
}

func TestScreenshotWriteFailureDoesNotAppendJSON(t *testing.T) {
	s := newLocalTestServer(t)
	ctx, cancel := context.WithCancel(s.ctx)
	s.computers["session"] = &computerSession{info: v1.ComputerSession{ID: "session", MachineID: "local", Kind: "browser"}, ctx: ctx, cancel: cancel}
	req := httptest.NewRequest(http.MethodGet, "/screenshot", nil)
	req.SetPathValue("machine", "local")
	req.SetPathValue("session", "session")
	w := &faultResponseWriter{writeErr: io.ErrClosedPipe}
	s.withComputer(w, req, "browser", func(_ context.Context, _ *computerSession) error {
		return sendScreenshot(w, []byte("PNG"))
	})
	if len(w.statuses) != 1 || w.statuses[0] != http.StatusOK || w.writes != 1 || w.Header().Get("Content-Type") != "image/png" || len(w.deadlines) != 1 {
		t.Fatalf("screenshot failure rewrote the response: %+v", w)
	}
}

func TestDownloadDeadlineFailureDoesNotCommitBody(t *testing.T) {
	failure := errors.New("deadline failure")
	w := &faultResponseWriter{deadlineErr: failure}
	d := &downloadWriter{w: w}
	if n, err := d.Write([]byte("data")); n != 0 || !errors.Is(err, failure) || d.started || w.writes != 0 {
		t.Fatalf("deadline failure committed a download: n=%d err=%v started=%v writes=%d", n, err, d.started, w.writes)
	}
	// Wrappers without deadline support still support ordinary responses.
	recorder := httptest.NewRecorder()
	d = &downloadWriter{w: recorder}
	if n, err := d.Write([]byte("data")); n != 4 || err != nil || !d.started || recorder.Body.String() != "data" {
		t.Fatalf("unsupported deadline prevented download: n=%d err=%v", n, err)
	}
}

func TestDownloadErrorsBeforeAndAfterStreaming(t *testing.T) {
	s := newLocalTestServer(t)
	if n, err := s.local.Upload("file", strings.NewReader("data")); n != 4 || err != nil {
		t.Fatalf("upload fixture: n=%d err=%v", n, err)
	}
	for _, tc := range []struct {
		name   string
		path   string
		writer *faultResponseWriter
		status int
	}{
		{name: "missing file", path: "missing", writer: &faultResponseWriter{}, status: http.StatusNotFound},
		{name: "write failure", path: "file", writer: &faultResponseWriter{writeErr: io.ErrClosedPipe}, status: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "/file?path="+tc.path, nil)
			r.SetPathValue("machine", "local")
			s.download(tc.writer, r)
			if len(tc.writer.statuses) != 1 || tc.writer.statuses[0] != tc.status || tc.writer.writes != 1 {
				t.Fatalf("download rewrote status/body: %+v", tc.writer)
			}
			if tc.status == http.StatusOK {
				if tc.writer.Header().Get("Gam-Error") != "download_failed" || tc.writer.Header().Get("Content-Type") != "application/octet-stream" {
					t.Fatalf("stream failure lost error trailer: %v", tc.writer.Header())
				}
			} else if tc.writer.Header().Get("Trailer") != "" || tc.writer.Header().Get("Content-Type") != "application/json" {
				t.Fatalf("pre-stream failure lost JSON status: %v", tc.writer.Header())
			}
		})
	}
}

func TestNewRejectsInvalidConfiguration(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Config)
		want   string
	}{
		{name: "short token", change: func(c *Config) { c.Token = "short" }, want: "token must"},
		{name: "token whitespace", change: func(c *Config) { c.Token += " " }, want: "token must"},
		{name: "no backend", change: func(c *Config) { c.Workspace = "" }, want: "at least one backend"},
		{name: "negative upload limit", change: func(c *Config) { c.MaxUploadBytes = -1 }, want: "MaxUploadBytes"},
		{name: "upload limit above ceiling", change: func(c *Config) { c.MaxUploadBytes = machine.MaxUploadCeilingBytes + 1 }, want: "MaxUploadBytes"},
		{name: "no allowlist", change: func(c *Config) { c.DockerScope = "scope" }, want: "explicit image allowlist"},
		{name: "empty image", change: func(c *Config) { c.AllowedImages = []string{""} }, want: "empty allowed image"},
		{name: "browser without workspace", change: func(c *Config) {
			c.Workspace = ""
			c.DockerScope = "scope"
			c.AllowedImages = []string{"image"}
			c.BrowserExecutable = "browser"
		}, want: "local workspace"},
		{name: "origins without browser", change: func(c *Config) { c.BrowserOrigins = []string{"http://localhost"} }, want: "origins require"},
		{name: "origin path", change: func(c *Config) {
			c.BrowserExecutable = "browser"
			c.BrowserOrigins = []string{"https://localhost/path"}
		}, want: "without path or query"},
		{name: "no worker", change: func(c *Config) { c.WorkerPath = "" }, want: "worker path required"},
		{name: "invalid state", change: func(c *Config) { c.StateDir = c.Workspace }, want: "outside the workspace"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{Token: strings.Repeat("t", 32), Workspace: t.TempDir(), StateDir: t.TempDir(), WorkerPath: "worker"}
			tc.change(&cfg)
			s, err := New(cfg)
			if s != nil {
				closeServerTestResource(t, s)
				t.Fatal("invalid configuration created a server")
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q, got %v", tc.want, err)
			}
		})
	}
}
