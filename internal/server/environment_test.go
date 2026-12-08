package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

func TestHostEnvironmentInHealthAndMachineAPIs(t *testing.T) {
	s := newLocalTestServer(t)
	t.Setenv("GAM_TEST_SECRET", "private-environment-value")
	for _, path := range []string{"/healthz", "/v1/machines", "/v1/machines/local"} {
		t.Run(path, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, path, nil)
			if path != "/healthz" {
				r.Header.Set("Authorization", "Bearer "+strings.Repeat("t", 32))
			}
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			if w.Code != http.StatusOK {
				t.Fatalf("HTTP status = %d, want 200", w.Code)
			}
			var record map[string]any
			if path == "/v1/machines" {
				var records []map[string]any
				if err := json.Unmarshal(w.Body.Bytes(), &records); err != nil || len(records) != 1 {
					t.Fatalf("decode machine list: count=%d, error=%v", len(records), err)
				}
				record = records[0]
			} else if err := json.Unmarshal(w.Body.Bytes(), &record); err != nil {
				t.Fatal(err)
			}
			for key, want := range map[string]string{
				"os": runtime.GOOS, "arch": runtime.GOARCH, "defaultShell": DefaultShellForBackend("local"),
			} {
				if record[key] != want {
					t.Errorf("%s = %v, want %q", key, record[key], want)
				}
			}
			if path == "/healthz" {
				if record["status"] != "ok" || len(record) != 4 {
					t.Error("health response must retain status and expose only host environment fields")
				}
			} else if record["id"] != "local" || record["backend"] != "local" || record["workspace"] != "local" || record["terminal"] != true {
				t.Error("local machine response lost existing fields")
			}
			for _, secret := range []string{strings.Repeat("t", 32), "private-environment-value"} {
				if strings.Contains(w.Body.String(), secret) {
					t.Error("response exposed a secret")
				}
			}
		})
	}
}

type environmentContainerBackend struct {
	machine.ContainerBackend
	backend string
}

func (b *environmentContainerBackend) ListMachines(context.Context) ([]machine.ContainerInfo, error) {
	return []machine.ContainerInfo{{Info: machine.Info{
		ID: strings.Repeat("a", 64), Backend: b.backend, State: machine.Running,
	}}}, nil
}

func (*environmentContainerBackend) Close() error { return nil }

func TestMachineListReportsContainerEnvironment(t *testing.T) {
	for _, backend := range []string{"docker", "wslc"} {
		t.Run(backend, func(t *testing.T) {
			s := newLocalTestServer(t)
			s.docker = &environmentContainerBackend{backend: backend}
			s.containerRuntime = backend
			r := httptest.NewRequest(http.MethodGet, "/v1/machines", nil)
			r.Header.Set("Authorization", "Bearer "+strings.Repeat("t", 32))
			w := httptest.NewRecorder()
			s.ServeHTTP(w, r)
			var records []map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &records); err != nil || w.Code != http.StatusOK || len(records) != 2 {
				t.Fatalf("machine list: status=%d count=%d error=%v", w.Code, len(records), err)
			}
			for _, record := range records {
				if record["backend"] != backend {
					continue
				}
				if record["os"] != "linux" || record["defaultShell"] != "/bin/sh" {
					t.Error("container did not report its Linux environment")
				}
				if _, ok := record["arch"]; ok {
					t.Error("container reported an unknown architecture")
				}
				return
			}
			t.Fatal("container missing from machine list")
		})
	}
}
