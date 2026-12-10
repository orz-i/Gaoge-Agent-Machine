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
	want := v1.ConnectStatus{Version: 1, InstanceID: "instance", PID: 42, ProcessRunning: true, TunnelState: v1.TunnelConnected}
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
