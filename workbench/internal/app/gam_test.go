package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func TestGAMAdapterReadsMachinesAndManagementStatus(t *testing.T) {
	const token = "test-token"
	now := time.Date(2026, 12, 10, 10, 11, 12, 0, time.UTC)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+token {
			t.Errorf("authorization = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/machines":
			encodeFixture(t, w, []v1.Machine{{ID: "m-1", Backend: "docker", State: v1.Running, Workspace: "w-1", OS: "linux", Arch: "amd64", Terminal: true}})
		case "/v1/management/status":
			encodeFixture(t, w, v1.ConnectStatus{
				Version: 1, InstanceID: "instance-1", PID: 42, ProcessRunning: true,
				LocalAPI:    v1.LocalAPIStatus{Listening: true, Address: "127.0.0.1:43123"},
				TunnelState: v1.TunnelDisconnected,
				StartedAt:   now, UpdatedAt: now,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	profile, err := NewProfile("test", server.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	api, err := NewGAM(profile)
	if err != nil {
		t.Fatal(err)
	}
	defer api.Close()
	snapshot := api.Read(context.Background())
	if snapshot.MachineError != "" || len(snapshot.Machines) != 1 || snapshot.Machines[0].ID != "m-1" {
		t.Fatalf("machine snapshot = %+v", snapshot)
	}
	if snapshot.Machines[0].Backend != "docker" || !MachineEligible(snapshot.Machines[0]) || !ContainerMachine(snapshot.Machines[0]) {
		t.Fatalf("formal docker DTO was not workflow-eligible: %+v", snapshot.Machines[0])
	}
	if snapshot.Status.Service != Running || snapshot.Status.LocalAPI != Connected || snapshot.Status.Tunnel != Disconnected {
		t.Fatalf("status snapshot = %+v", snapshot.Status)
	}
}

func TestGAMAdapterDoesNotInferStatusFromMachineSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/machines" {
			writeFixture(t, w, `[{"id":"m-1","state":"running"}]`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		writeFixture(t, w, `{"code":"not_found","message":"private-response-detail"}`)
	}))
	defer server.Close()

	profile, err := NewProfile("test", server.URL, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	api, err := NewGAM(profile)
	if err != nil {
		t.Fatal(err)
	}
	defer api.Close()
	snapshot := api.Read(context.Background())
	if len(snapshot.Machines) != 1 {
		t.Fatalf("machines = %+v", snapshot.Machines)
	}
	if snapshot.Status.Service != Unknown || snapshot.Status.LocalAPI != Unavailable || snapshot.Status.Tunnel != Unknown {
		t.Fatalf("machine success inferred connection: %+v", snapshot.Status)
	}
	if strings.Contains(snapshot.Status.LastError, "private-response-detail") {
		t.Fatalf("raw API error leaked: %q", snapshot.Status.LastError)
	}
}

func TestGAMAdapterRedactsInvalidManagementResponse(t *testing.T) {
	const sensitive = "private-response-detail"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/machines":
			writeFixture(t, w, `[]`)
		case "/v1/management/status":
			writeFixture(t, w, `{"version":1,"instance_id":"i","pid":1,"process_running":true,"local_api":{"listening":true,"address":"0.0.0.0:1234"},"tunnel_state":"connected","started_at":"2026-12-10T10:11:12Z","updated_at":"2026-12-10T10:11:12Z","detail":"`+sensitive+`"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	profile, err := NewProfile("test", server.URL, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	api, err := NewGAM(profile)
	if err != nil {
		t.Fatal(err)
	}
	defer api.Close()
	snapshot := api.Read(context.Background())
	if snapshot.Status.Service != Unknown || snapshot.Status.LocalAPI != Unavailable || snapshot.Status.Tunnel != Unknown {
		t.Fatalf("invalid management status mapping = %+v", snapshot.Status)
	}
	if strings.Contains(snapshot.Status.LastError, sensitive) {
		t.Fatalf("raw management error leaked: %q", snapshot.Status.LastError)
	}
}

func TestGAMAdapterMapsFormalStoppedStatus(t *testing.T) {
	now := time.Date(2026, 12, 10, 10, 11, 12, 0, time.UTC)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/machines":
			writeFixture(t, w, `[]`)
		case "/v1/management/status":
			encodeFixture(t, w, v1.ConnectStatus{
				Version: 1, InstanceID: "instance-stopped", PID: 42, ProcessRunning: false,
				LocalAPI: v1.LocalAPIStatus{Listening: false}, TunnelState: v1.TunnelStopped,
				StartedAt: now, UpdatedAt: now,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	profile, err := NewProfile("test", server.URL, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	api, err := NewGAM(profile)
	if err != nil {
		t.Fatal(err)
	}
	defer api.Close()
	snapshot := api.Read(context.Background())
	if snapshot.Status.Service != Stopped || snapshot.Status.LocalAPI != Disconnected || snapshot.Status.Tunnel != Stopped {
		t.Fatalf("formal stopped status = %+v", snapshot.Status)
	}
}
