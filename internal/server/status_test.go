package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

func TestManagementStatusUsesExistingAuthentication(t *testing.T) {
	worker, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(t.TempDir(), "state")
	if err := platform.MkdirAllPrivate(state); err != nil {
		t.Fatal(err)
	}
	want := v1.ConnectStatus{OperationRevision: v1.OperationWireRevision, Version: 1, InstanceID: "instance", PID: 42, ProcessRunning: true, TunnelState: v1.TunnelConnected}
	s, err := New(Config{Token: strings.Repeat("t", 32), Workspace: t.TempDir(), StateDir: state, WorkerPath: worker, ConnectStatus: func() v1.ConnectStatus { return want }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close() //nolint:errcheck // Test cleanup.
	for _, tc := range []struct {
		name   string
		token  string
		status int
	}{
		{name: "missing token", status: http.StatusUnauthorized},
		{name: "valid token", token: strings.Repeat("t", 32), status: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/v1/management/status", nil)
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			response := httptest.NewRecorder()
			s.ServeHTTP(response, req)
			if response.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", response.Code, tc.status, response.Body)
			}
			if tc.status == http.StatusOK {
				var got v1.ConnectStatus
				if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil || got != want {
					t.Fatalf("status response = %+v, %v", got, err)
				}
			}
		})
	}
}

func TestStandaloneProtocolRequiresBearerNotHealth(t *testing.T) {
	worker, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(t.TempDir(), "state")
	if err := platform.MkdirAllPrivate(state); err != nil {
		t.Fatal(err)
	}
	token := strings.Repeat("t", 32)
	s, err := New(Config{Token: token, Workspace: t.TempDir(), StateDir: state, WorkerPath: worker})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close() //nolint:errcheck // Test cleanup.
	for _, tc := range []struct {
		path, token string
		code        int
	}{
		{"/healthz", "", 200}, {"/v1/management/protocol", "", 401}, {"/v1/management/protocol", token, 200},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.path, nil)
		if tc.token != "" {
			req.Header.Set("Authorization", "Bearer "+tc.token)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != tc.code {
			t.Fatalf("%s %d, want %d", tc.path, w.Code, tc.code)
		}
		if tc.token != "" {
			var p v1.OperationProtocol
			if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil || p.OperationRevision != v1.OperationWireRevision {
				t.Fatalf("protocol = %+v, %v", p, err)
			}
		}
	}
}
