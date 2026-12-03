//go:build windows

package integration_test

import (
	"bytes"
	"context"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/server"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

func TestServerWSLCContainerLifecycleAndRestartRecovery(t *testing.T) {
	image := os.Getenv("GAM_WSLC_GUEST_IMAGE")
	if image == "" {
		t.Skip("set GAM_WSLC_GUEST_IMAGE to run real Windows WSLC server integration")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	token := strings.Repeat("w", 40)
	cfg := server.Config{
		Token:            token,
		ContainerRuntime: "wslc",
		DockerScope:      "gam-wslc-srv-it",
		AllowedImages:    []string{image},
		WSLCOptions:      machine.WSLCOptions{WorkspaceVHDBytes: 64 << 20},
	}

	srv1, err := server.New(cfg)
	if err != nil {
		t.Fatalf("server.New(1): %v", err)
	}
	ts1 := httptest.NewServer(srv1)
	c1, err := client.New(ts1.URL, token)
	if err != nil {
		ts1.Close()
		if closeErr := srv1.Close(); closeErr != nil {
			t.Logf("srv1.Close cleanup: %v", closeErr)
		}
		t.Fatalf("client.New(1): %v", err)
	}

	ws, err := c1.CreateWorkspace(ctx)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	m, err := c1.CreateMachine(ctx, v1.CreateMachine{Image: image, Workspace: ws.ID})
	if err != nil {
		t.Fatalf("CreateMachine: %v", err)
	}
	if m.Backend != "wslc" || !m.Terminal {
		t.Fatalf("unexpected machine: %+v", m)
	}
	if err := c1.StartMachine(ctx, m.ID); err != nil {
		t.Fatalf("StartMachine: %v", err)
	}

	// Upload & download file over HTTP against WSLC backend.
	if _, err := c1.Upload(ctx, m.ID, "hello.txt", strings.NewReader("from-wslc-server")); err != nil {
		t.Fatalf("Upload: %v", err)
	}
	var dl bytes.Buffer
	if _, err := c1.Download(ctx, m.ID, "hello.txt", &dl); err != nil {
		t.Fatalf("Download: %v", err)
	}
	if dl.String() != "from-wslc-server" {
		t.Fatalf("Download = %q", dl.String())
	}

	// Submit durable Operation, shut down srv1 mid-run, restart srv2 with same scope, and recover receipt.
	opReq := machine.OperationRequest{
		Command: machine.Command{Args: []string{"/bin/sh", "-c", "printf x >> once.txt; printf first; sleep 2; printf second"}},
	}
	if _, err := c1.SubmitOperation(ctx, m.ID, "wslc-restart-op", opReq); err != nil {
		t.Fatalf("SubmitOperation: %v", err)
	}
	ts1.Close()
	if err := srv1.Close(); err != nil {
		t.Fatalf("srv1.Close: %v", err)
	}

	srv2, err := server.New(cfg)
	if err != nil {
		t.Fatalf("server.New(2): %v", err)
	}
	ts2 := httptest.NewServer(srv2)
	defer func() {
		ts2.Close()
		if err := srv2.Close(); err != nil {
			t.Errorf("srv2.Close: %v", err)
		}
	}()
	c2, err := client.New(ts2.URL, token)
	if err != nil {
		t.Fatalf("client.New(2): %v", err)
	}
	defer func() {
		if err := c2.StopMachine(context.Background(), m.ID); err != nil {
			t.Logf("StopMachine(%s) cleanup: %v", m.ID, err)
		}
		if err := c2.RemoveMachine(context.Background(), m.ID); err != nil {
			t.Errorf("RemoveMachine: %v", err)
		}
		if err := c2.RemoveWorkspace(context.Background(), ws.ID); err != nil {
			t.Errorf("RemoveWorkspace: %v", err)
		}
	}()

	var finalRec machine.OperationReceipt
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		r, err := c2.QueryOperation(ctx, m.ID, "wslc-restart-op")
		if err != nil {
			t.Fatalf("QueryOperation after restart: %v", err)
		}
		if r.Terminal() {
			finalRec = r
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if finalRec.State != machine.OperationSucceeded {
		t.Fatalf("recovered receipt = %+v, want succeeded", finalRec)
	}
	ch, err := c2.ReadOutput(ctx, m.ID, "wslc-restart-op", "stdout", 0, 1024)
	if err != nil || string(ch.Data) != "firstsecond" {
		t.Fatalf("recovered stdout = %+v, %v", ch, err)
	}
	var once bytes.Buffer
	if _, err := c2.Download(ctx, m.ID, "once.txt", &once); err != nil || once.String() != "x" {
		t.Fatalf("side effect once.txt = %q, %v", once.String(), err)
	}
}
