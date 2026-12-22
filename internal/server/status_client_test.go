package server_test

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/server"
)

func TestManagementStatusReadsFormalResponseFromServer(t *testing.T) {
	worker, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	stateDir := filepath.Join(t.TempDir(), "state")
	if err := platform.MkdirAllPrivate(stateDir); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 10, 10, 11, 12, 0, time.UTC)
	const token = "server-status-token-012345678901234567890"
	want := v1.ConnectStatus{
		OperationRevision: v1.OperationWireRevision, Version: 1, InstanceID: "server-instance", PID: 42, ProcessRunning: true,
		LocalAPI:    v1.LocalAPIStatus{Listening: true, Address: "127.0.0.1:43123"},
		TunnelState: v1.TunnelConnected, StartedAt: now, UpdatedAt: now,
	}
	host, err := server.New(server.Config{
		Token: token, Workspace: t.TempDir(), StateDir: stateDir, WorkerPath: worker,
		ConnectStatus: func() v1.ConnectStatus { return want },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := host.Close(); err != nil {
			t.Error(err)
		}
	})
	httpServer := httptest.NewServer(host)
	t.Cleanup(httpServer.Close)
	c, err := client.New(httpServer.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	got, err := c.ManagementStatus(context.Background())
	if err != nil || got != want {
		t.Fatalf("formal server response = %+v, %v; want %+v", got, err, want)
	}
}
