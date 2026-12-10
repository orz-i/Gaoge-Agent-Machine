package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/connectstate"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/daemon"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/server"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/tunnel"
)

func TestConnectCLIEnrollmentAndRestart(t *testing.T) {
	t.Parallel()
	shell := server.DefaultShellForBackend("local")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var pairs atomic.Int32
	served := make(chan error, 2)
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/machines/tunnel/pair" {
			pairs.Add(1)
			var body struct {
				PairingToken string                  `json:"pairingToken"`
				Name         string                  `json:"name"`
				OS           string                  `json:"os"`
				Arch         string                  `json:"arch"`
				DefaultShell string                  `json:"defaultShell"`
				Machines     []tunnel.PairingMachine `json:"machines"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.PairingToken != "one-time-secret" || body.Name != "test PC" {
				t.Error("CLI pairing request is incorrect: ", err)
			}
			if body.OS != runtime.GOOS || body.Arch != runtime.GOARCH || body.DefaultShell != shell {
				t.Error("CLI pairing request is missing host environment metadata")
			}
			if len(body.Machines) != 1 || body.Machines[0].ID != "local" || body.Machines[0].OS != runtime.GOOS || body.Machines[0].Arch != runtime.GOARCH || body.Machines[0].DefaultShell != shell {
				t.Error("CLI pairing request is missing local machine environment metadata")
			}
			if _, err := io.WriteString(w, `{"data":{"nodePublicID":"machnode_cli","tunnelToken":"tunnel-secret","tunnelPath":"/api/v1/machines/tunnel/connect"}}`); err != nil {
				t.Error(err)
			}
			return
		}
		if r.URL.Path != "/api/v1/machines/tunnel/connect" || r.Header.Get("Authorization") != "Bearer tunnel-secret" || r.Header.Get("X-GAM-Node-ID") != "machnode_cli" {
			http.Error(w, "incorrect tunnel request", 400)
			return
		}
		upgrader := websocket.Upgrader{}
		ws, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			served <- err
			return
		}
		defer ws.Close() //nolint:errcheck // Test connection cleanup after the assertions.
		if err := ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"req_start","streamID":"cli","method":"GET","path":"/v1/machines","headers":{"Authorization":["Bearer fake"]}}`)); err != nil {
			served <- err
			return
		}
		if err := ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"req_end","streamID":"cli"}`)); err != nil {
			served <- err
			return
		}
		if err := ws.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
			served <- err
			return
		}
		status := 0
		var body bytes.Buffer
		for {
			kind, data, err := ws.ReadMessage()
			if err != nil {
				served <- err
				return
			}
			if kind == websocket.BinaryMessage {
				if len(data) < 6 || data[0] != 2 || data[1] != 0 || data[2] != 3 || string(data[3:6]) != "cli" {
					served <- io.ErrUnexpectedEOF
					return
				}
				body.Write(data[6:])
				continue
			}
			var frame struct {
				Type   string `json:"type"`
				Status int    `json:"status"`
			}
			if err := json.Unmarshal(data, &frame); err != nil {
				served <- err
				return
			}
			if frame.Type == "res_start" {
				status = frame.Status
			}
			if frame.Type == "res_end" {
				var machines []v1.Machine
				if err := json.Unmarshal(body.Bytes(), &machines); err != nil || status != 200 || len(machines) != 1 || machines[0].ID != "local" {
					t.Errorf("CLI handler response: status=%d error=%v", status, err)
				} else if machines[0].OS != runtime.GOOS || machines[0].Arch != runtime.GOARCH || machines[0].DefaultShell != shell {
					t.Error("tunneled machine response is missing environment metadata")
				}
				served <- nil
				// Keep the tunnel open until the CLI is stopped by its context.
				for {
					if _, _, err := ws.ReadMessage(); err != nil {
						return
					}
				}
			}
		}
	}))
	defer hub.Close()
	stateDir := filepath.Join(t.TempDir(), "state")
	workspace := t.TempDir()
	for iteration := range 2 {
		args := []string{"connect", "--state-dir", stateDir, "--workspace", workspace}
		if iteration == 0 {
			args = append(args, "--server", hub.URL, "--pair", "one-time-secret", "--name", "test PC")
		}
		commandCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		var stdout, stderr bytes.Buffer
		go func() { done <- run(commandCtx, args, strings.NewReader(""), &stdout, &stderr) }()
		select {
		case err := <-served:
			if err != nil {
				t.Error(err)
			}
		case err := <-done:
			stop()
			t.Fatalf("connect exited early: %v %s", err, stderr.String())
		case <-ctx.Done():
			stop()
			t.Fatal("connect did not serve GAM HTTP requests")
		}
		runtimeStatus, err := connectstate.LoadRuntime(stateDir)
		if err != nil || !runtimeStatus.LocalAPI.Listening || runtimeStatus.LocalAPI.Address == "" {
			t.Fatalf("local management discovery: %+v %v", runtimeStatus, err)
		}
		managementRequest, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+runtimeStatus.LocalAPI.Address+"/v1/management/status", nil)
		if err != nil {
			t.Fatal(err)
		}
		localToken, err := connectstate.LoadToken(stateDir)
		if err != nil {
			t.Fatal(err)
		}
		managementRequest.Header.Set("Authorization", "Bearer "+localToken)
		managementResponse, err := http.DefaultClient.Do(managementRequest)
		if err != nil {
			t.Fatal("local management request: ", err)
		}
		var liveStatus v1.ConnectStatus
		decodeErr := json.NewDecoder(managementResponse.Body).Decode(&liveStatus)
		closeErr := managementResponse.Body.Close()
		if closeErr != nil || decodeErr != nil || managementResponse.StatusCode != http.StatusOK || liveStatus.InstanceID != runtimeStatus.InstanceID || liveStatus.TunnelState != v1.TunnelConnected {
			t.Fatalf("local management status: HTTP %d status=%+v decode=%v close=%v", managementResponse.StatusCode, liveStatus, decodeErr, closeErr)
		}
		stop()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("connect shutdown: %v %s", err, stderr.String())
			}
		case <-ctx.Done():
			t.Fatal("connect did not exit on cancellation")
		}
		if strings.Contains(stdout.String()+stderr.String(), "tunnel-secret") || strings.Contains(stdout.String()+stderr.String(), "one-time-secret") {
			t.Fatal("CLI exposed secret credentials")
		}
		credentials, err := tunnel.LoadCredentials(filepath.Join(stateDir, "tunnel-credentials.json"))
		if err != nil || credentials.NodePublicID != "machnode_cli" {
			t.Fatalf("default credentials path: %+v %v", credentials, err)
		}
	}
	if pairs.Load() != 1 {
		t.Fatalf("restart paired again: %d exchanges", pairs.Load())
	}
}

func TestConnectOptions(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"--pair", "token"}, {"unexpected"}, {"--unknown"}} {
		if _, err := parseConnectOptions(args, io.Discard); err == nil {
			t.Errorf("invalid connect arguments accepted: %v", args)
		}
	}
	opts, err := parseConnectOptions([]string{"--state-dir", "state", "--workspace", "workspace", "--credentials-file", "custom.json", "--allow-insecure-http"}, io.Discard)
	if err != nil || opts.credentialsFile != "custom.json" || !opts.allowInsecure || opts.workspace != "workspace" {
		t.Fatalf("connect options: %+v %v", opts, err)
	}
	opts, err = parseConnectOptions([]string{"--state-dir", "state"}, io.Discard)
	if err != nil || opts.credentialsFile != filepath.Join("state", "tunnel-credentials.json") {
		t.Fatalf("default credentials file: %+v %v", opts, err)
	}
	for _, address := range []string{"127.0.0.1:0", "[::1]:0"} {
		opts, err = parseConnectOptions([]string{"--state-dir", "state", "--local-listen", address}, io.Discard)
		if err != nil || opts.localListen != address {
			t.Fatalf("local listener option %q: %+v %v", address, opts, err)
		}
	}
	if _, err := parseConnectOptions([]string{"--state-dir", "state", "--local-listen", "localhost:0"}, io.Discard); err == nil {
		t.Fatal("hostname local listener accepted")
	}
}

func TestConnectDaemonArgsPropagateLocalListener(t *testing.T) {
	opts, err := parseConnectOptions([]string{"--state-dir", "state", "--local-listen", "127.0.0.1:43123"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	args := connectDaemonArgs(opts, server.Config{})
	if len(args) < 2 || args[0] != "--local-listen" || args[1] != "127.0.0.1:43123" {
		t.Fatalf("daemon args = %v", args)
	}
	saved, err := optionsFromDaemonConfig(daemon.Config{CredentialsFile: "credentials.json", Workspace: "workspace", StateDir: "state", ExtraArgs: args})
	if err != nil || saved.localListen != "127.0.0.1:43123" {
		t.Fatalf("persisted daemon listener = %+v, %v", saved, err)
	}
}

func TestDaemonStatusDoesNotCallSavedConnectedStateLive(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if err := platform.MkdirAllPrivate(dir); err != nil {
		t.Fatal(err)
	}
	runtime := connectstate.New(dir)
	if err := runtime.Start(strings.Repeat("d", 64)); err != nil {
		t.Fatal(err)
	}
	if err := runtime.SetLocalAPI("127.0.0.1:43124"); err != nil {
		t.Fatal(err)
	}
	if err := runtime.SetTunnelState(v1.TunnelConnected); err != nil {
		t.Fatal(err)
	}
	if err := runtime.Close(); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := writeConnectRuntimeStatus(context.Background(), &output, dir); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "unverified") || !strings.Contains(output.String(), "tunnel: stopped") || strings.Contains(output.String(), "verified through local API") {
		t.Fatalf("daemon status output claims a stale runtime is live: %s", output.String())
	}
}

func TestTunnelCapabilitiesPreserveConfiguredMachines(t *testing.T) {
	shell := server.DefaultShellForBackend("local")
	machines := []v1.Machine{
		{ID: "local", Backend: "local", State: v1.Running, Terminal: true, Browser: true, OS: runtime.GOOS, Arch: runtime.GOARCH, DefaultShell: shell},
		{ID: "machine-id", Backend: "docker", State: v1.Stopped, Terminal: true, Desktop: true, OS: "linux", Arch: "arm64", DefaultShell: "/bin/sh"},
	}
	capabilities := tunnelCapabilities([]string{"local", "docker"}, machines)
	if len(capabilities.Backends) != 2 || capabilities.Backends[1] != "docker" || len(capabilities.Machines) != 2 {
		t.Fatalf("capabilities: %+v", capabilities)
	}
	if !capabilities.Machines[0].Browser || !capabilities.Machines[1].Desktop || capabilities.Machines[1].State != "stopped" {
		t.Fatalf("machine capabilities: %+v", capabilities.Machines)
	}
	if capabilities.OS != runtime.GOOS || capabilities.Arch != runtime.GOARCH || capabilities.DefaultShell != shell {
		t.Fatalf("host environment capabilities: %+v", capabilities)
	}
	for i, want := range machines {
		got := capabilities.Machines[i]
		if got.OS != want.OS || got.Arch != want.Arch || got.DefaultShell != want.DefaultShell {
			t.Errorf("machine %s environment was not preserved: %+v", want.ID, got)
		}
	}
}

func TestConnectRejectsInvalidWorkspaceBeforePairing(t *testing.T) {
	t.Parallel()
	called := atomic.Bool{}
	hub := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { called.Store(true) }))
	defer hub.Close()
	state := filepath.Join(t.TempDir(), "state")
	err := runConnect(context.Background(), []string{"--server", hub.URL, "--pair", "token", "--state-dir", state, "--workspace", filepath.Join(t.TempDir(), "missing")}, io.Discard, io.Discard)
	if err == nil || called.Load() {
		t.Fatalf("invalid workspace consumed pairing token: %v", err)
	}
	if _, err := os.Stat(filepath.Join(state, "tunnel-credentials.json")); !os.IsNotExist(err) {
		t.Fatalf("invalid configuration wrote credentials: %v", err)
	}
}
