package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGAMAdapterReadsMachinesAndManagementStatus(t *testing.T) {
	const token = "test-token"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+token {
			t.Errorf("authorization = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/machines":
			_, _ = w.Write([]byte(`[{"id":"m-1","backend":"docker","state":"running","workspace":"w-1","os":"linux","arch":"amd64"}]`))
		case "/v1/management/status":
			_, _ = w.Write([]byte(`{"service":"running","local_api":"connected","tunnel":"disconnected"}`))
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
	if snapshot.Status.Service != Running || snapshot.Status.LocalAPI != Connected || snapshot.Status.Tunnel != Disconnected {
		t.Fatalf("status snapshot = %+v", snapshot.Status)
	}
}

func TestGAMAdapterDoesNotInferStatusFromMachineSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/machines" {
			_, _ = w.Write([]byte(`[{"id":"m-1","state":"running"}]`))
			return
		}
		http.NotFound(w, r)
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
	if snapshot.Status.LocalAPI != Unavailable || snapshot.Status.Tunnel != Unknown {
		t.Fatalf("machine success inferred connection: %+v", snapshot.Status)
	}
}
