package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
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

func TestLocalIOOnlyDiscoversCapabilitiesOnInspect(t *testing.T) {
	s := newLocalTestServer(t)
	s.allowHostDesktop = true
	checks := 0
	s.hostDesktopReady = func() bool {
		checks++
		return checks == 1
	}
	const base = "/v1/machines/local"
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{"GET", "/files", "", 200},
		{"PUT", "/file?path=test", "old", 200},
		{"POST", "/files/search", `{"query":"old"}`, 200},
		{"POST", "/files/patch", `{"path":"test","old_text":"old","new_text":"new"}`, 200},
		{"GET", "/file?path=test", "", 200},
		{"DELETE", "/file?path=test", "", 204},
		{"GET", "/operations/missing/events", "", 404},
	} {
		w := authenticatedPreviewRequest(s, tc.method, base+tc.path, strings.NewReader(tc.body))
		if w.Code != tc.status || checks != 0 {
			t.Fatalf("%s %s: status=%d desktop checks=%d body=%s", tc.method, tc.path, w.Code, checks, w.Body)
		}
	}
	for _, ready := range []bool{true, false} {
		w := authenticatedPreviewRequest(s, http.MethodGet, base, nil)
		var m v1.Machine
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &m) != nil || m.Desktop != ready || m.DefaultShell != DefaultShellForBackend("local") {
			t.Fatalf("inspect with desktop ready=%t: status=%d body=%s", ready, w.Code, w.Body)
		}
	}
}

type unavailableIOBackend struct{ machine.ContainerBackend }

func (*unavailableIOBackend) Inspect(context.Context, string) (machine.ContainerInfo, error) {
	return machine.ContainerInfo{}, context.DeadlineExceeded
}

func TestIOTargetRequiresConfiguredLocalOrInspectedContainer(t *testing.T) {
	s := &Server{docker: &unavailableIOBackend{}}
	for _, tc := range []struct {
		id     string
		status int
	}{
		{"local", http.StatusNotFound},
		{"invalid", http.StatusNotFound},
		{strings.Repeat("a", 64), http.StatusGatewayTimeout},
	} {
		for _, handler := range []http.HandlerFunc{s.events, s.listFiles} {
			r := eventsRequest("")
			r.SetPathValue("machine", tc.id)
			w := httptest.NewRecorder()
			handler(w, r)
			if w.Code != tc.status {
				t.Fatalf("machine %q: status=%d body=%s", tc.id, w.Code, w.Body)
			}
		}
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
