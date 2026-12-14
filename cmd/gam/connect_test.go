package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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

func TestConnectBrowserDiscoveryAndDisable(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GAM_BROWSER_EXECUTABLE", executable)
	for _, tc := range []struct {
		name     string
		args     []string
		disabled bool
	}{
		{"automatic", nil, false},
		{"explicit without origins", []string{"--browser-executable", executable}, false},
		{"origin with discovery", []string{"--browser-origin", "https://example.test"}, false},
		{"disabled", []string{"--disable-browser"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts, err := parseConnectOptions(tc.args, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := connectServerConfig(opts, executable, strings.Repeat("t", 32))
			if err != nil {
				t.Fatal(err)
			}
			want := executable
			if tc.disabled {
				want = ""
			}
			if cfg.BrowserExecutable != want {
				t.Fatalf("browser=%q", cfg.BrowserExecutable)
			}
			args := opts.daemonConfig(executable, cfg.BrowserExecutable).ConnectArgs()
			if strings.Contains(strings.Join(args, " "), "--disable-browser") != tc.disabled {
				t.Fatalf("daemon args=%v", args)
			}
		})
	}
	for _, args := range [][]string{{"--disable-browser", "--browser-executable", executable}, {"--disable-browser", "--browser-executable="}, {"--disable-browser", "--browser-origin", "https://example.test"}} {
		if _, err := parseConnectOptions(args, io.Discard); err == nil || !strings.Contains(err.Error(), "--disable-browser") {
			t.Fatalf("flag conflict=%v", err)
		}
	}
}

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
				if err := assertTunnelShutdownRejected(ws); err != nil {
					served <- err
					return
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

func assertTunnelShutdownRejected(ws *websocket.Conn) error {
	if err := ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"req_start","streamID":"shutdown","method":"POST","path":"/v1/management/shutdown"}`)); err != nil {
		return err
	}
	if err := ws.WriteMessage(websocket.TextMessage, []byte(`{"type":"req_end","streamID":"shutdown"}`)); err != nil {
		return err
	}
	status := 0
	for {
		kind, data, err := ws.ReadMessage()
		if err != nil {
			return err
		}
		if kind != websocket.TextMessage {
			continue
		}
		var frame struct {
			Type     string `json:"type"`
			StreamID string `json:"streamID"`
			Status   int    `json:"status"`
		}
		if err := json.Unmarshal(data, &frame); err != nil {
			return err
		}
		if frame.StreamID != "shutdown" {
			continue
		}
		if frame.Type == "res_start" {
			status = frame.Status
		}
		if frame.Type == "res_end" {
			if status != http.StatusNotFound {
				return fmt.Errorf("tunneled shutdown returned %d; want 404", status)
			}
			return nil
		}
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
	if err != nil || opts.credentialsFile != "custom.json" || !opts.AllowInsecureHTTP || opts.workspace != "workspace" {
		t.Fatalf("connect options: %+v %v", opts, err)
	}
	opts, err = parseConnectOptions([]string{"--state-dir", "state"}, io.Discard)
	if err != nil || opts.credentialsFile != filepath.Join("state", "tunnel-credentials.json") {
		t.Fatalf("default credentials file: %+v %v", opts, err)
	}
	for _, address := range []string{"127.0.0.1:0", "[::1]:0"} {
		opts, err = parseConnectOptions([]string{"--state-dir", "state", "--local-listen", address}, io.Discard)
		if err != nil || opts.LocalListen != address {
			t.Fatalf("local listener option %q: %+v %v", address, opts, err)
		}
	}
	if _, err := parseConnectOptions([]string{"--state-dir", "state", "--local-listen", "localhost:0"}, io.Discard); err == nil {
		t.Fatal("hostname local listener accepted")
	}
	for _, args := range [][]string{{"--local-only", "--pair", "token", "--server", "https://example.test"}, {"--local-only", "--server", "https://example.test"}, {"--local-only", "--pair", "token"}} {
		if _, err := parseConnectOptions(args, io.Discard); err == nil || !strings.Contains(err.Error(), "--local-only cannot be combined") {
			t.Errorf("incompatible local-only options %v: %v", args, err)
		}
	}
}

func TestLocalOnlyFlagConflictsFailBeforeCreatingStateAndNormalModeStillRequiresCredentials(t *testing.T) {
	root := t.TempDir()
	state := filepath.Join(root, "state")
	workspace := filepath.Join(root, "workspace")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	err := runConnect(context.Background(), []string{"--local-only", "--server", "https://example.test", "--state-dir", state, "--workspace", workspace}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "--local-only cannot be combined") {
		t.Fatalf("incompatible mode was accepted: %v", err)
	}
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Fatalf("incompatible options caused state side effects: %v", err)
	}
	err = runConnect(context.Background(), []string{"--state-dir", state, "--workspace", workspace}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "load tunnel credentials") {
		t.Fatalf("normal mode did not require saved tunnel credentials: %v", err)
	}
}

func TestConnectLocalOnlyServesAuthenticatedAPIAndShutsDownCleanly(t *testing.T) {
	for _, mode := range []string{"connect", "daemon run"} {
		t.Run(mode, func(t *testing.T) { checkLocalOnlyManagement(t, mode) })
	}
}

func checkLocalOnlyManagement(t *testing.T, mode string) {
	t.Helper()
	stateDir := filepath.Join(t.TempDir(), "private-state")
	workspace := t.TempDir()
	args := []string{"--local-only", "--state-dir", stateDir, "--workspace", workspace, "--disable-browser"}
	run := runConnect
	if mode == "daemon run" {
		// Use a fake service manager to write the private service definition,
		// then exercise the same in-process entry point as the Windows task.
		root := t.TempDir()
		manager, err := daemon.NewManager(daemon.ManagerOptions{GOOS: "linux", HomeDir: root, ConfigHome: root, UserConfigDir: root, Runner: &daemonTestRunner{}})
		if err != nil {
			t.Fatal(err)
		}
		if err := runDaemonWithManager(t.Context(), append([]string{"install"}, args...), io.Discard, io.Discard, manager); err != nil {
			t.Fatal(err)
		}
		run, args = runDaemonService, []string{"--config", filepath.Join(root, "gam", "daemon.json")}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	commandCtx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	var stdout, stderr bytes.Buffer
	go func() {
		done <- run(commandCtx, args, &stdout, &stderr)
	}()

	var saved v1.ConnectStatus
	for {
		var err error
		saved, err = connectstate.LoadRuntime(stateDir)
		if err == nil && saved.LocalAPI.Listening {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("local-only connect exited early: %v %s", err, stderr.String())
		case <-ctx.Done():
			t.Fatal("local-only listener did not start")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if saved.TunnelState != v1.TunnelStopped || !saved.ProcessRunning {
		t.Fatalf("local-only startup status = %+v", saved)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "tunnel-credentials.json")); !os.IsNotExist(err) {
		t.Fatalf("local-only mode read or created tunnel credentials: %v", err)
	}
	token, err := connectstate.LoadToken(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+saved.LocalAPI.Address+"/v1/machines", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close() //nolint:errcheck // Read-only test response cleanup.
	if response.StatusCode != http.StatusOK {
		t.Fatalf("local-only management API status = %d", response.StatusCode)
	}
	live, err := connectstate.LiveStatus(ctx, stateDir, saved)
	if err != nil || live.InstanceID != saved.InstanceID || live.TunnelState != v1.TunnelStopped {
		t.Fatalf("same local runtime verification = %+v %v", live, err)
	}
	request, err = http.NewRequestWithContext(ctx, http.MethodPost, "http://"+saved.LocalAPI.Address+"/v1/management/shutdown", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	// The persistent credential alone cannot stop a restarted/reused listener.
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close() //nolint:errcheck // Read-only test response cleanup.
	if response.StatusCode != http.StatusConflict {
		t.Fatalf("shutdown without instance identity = %d", response.StatusCode)
	}
	request.Header.Set("X-GAM-Instance-ID", "previous-instance")
	request.Header.Set("X-GAM-PID", fmt.Sprint(saved.PID))
	request.Header.Set("X-GAM-Started-At", saved.StartedAt.Format(time.RFC3339Nano))
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	if err := response.Body.Close(); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusConflict {
		t.Fatalf("stale instance shutdown returned %d", response.StatusCode)
	}
	if err := connectstate.RequestShutdown(ctx, stateDir); err != nil {
		t.Fatalf("instance-bound authenticated shutdown: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("local-only shutdown: %v %s", err, stderr.String())
		}
	case <-ctx.Done():
		t.Fatal("authenticated shutdown did not stop listener")
	}
	stopped, err := connectstate.LoadRuntime(stateDir)
	if err != nil || stopped.ProcessRunning || stopped.LocalAPI.Listening || stopped.TunnelState != v1.TunnelStopped {
		t.Fatalf("shutdown metadata = %+v, %v", stopped, err)
	}
}

func TestLocalOnlyNeverContactsSavedGaogeServer(t *testing.T) {
	var outbound atomic.Int32
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		outbound.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer hub.Close()
	state := filepath.Join(t.TempDir(), "state")
	credentials := filepath.Join(state, "tunnel-credentials.json")
	if err := tunnel.SaveCredentials(credentials, tunnel.Credentials{ServerURL: hub.URL, NodePublicID: "saved-node", TunnelToken: "must-not-be-used", TunnelPath: "/api/v1/machines/tunnel/connect"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := runConnect(ctx, []string{"--local-only", "--state-dir", state, "--workspace", t.TempDir()}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if outbound.Load() != 0 {
		t.Fatalf("local-only contacted saved Gaoge server %d times", outbound.Load())
	}
	if err := os.WriteFile(credentials, []byte("invalid tunnel credentials"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveConnectCredentials(ctx, connectOptions{localOnly: true, credentialsFile: credentials}, nil); err != nil {
		t.Fatalf("local-only read invalid saved tunnel credentials: %v", err)
	}
}

func TestConnectDaemonArgsPropagateLocalListener(t *testing.T) {
	opts, err := parseConnectOptions([]string{"--state-dir", "state", "--local-listen", "127.0.0.1:43123"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	config := opts.daemonConfig("gam", "")
	args := config.ConnectArgs()
	if len(args) != 9 || args[7] != "--local-listen" || args[8] != "127.0.0.1:43123" {
		t.Fatalf("daemon args = %v", args)
	}
	saved, err := optionsFromDaemonConfig(config)
	if err != nil || saved.LocalListen != "127.0.0.1:43123" {
		t.Fatalf("persisted daemon listener = %+v, %v", saved, err)
	}
}

func TestDaemonLegacySettingsAndServiceArguments(t *testing.T) {
	// This is the argv-only format written by older GAM versions.
	var legacy daemon.Config
	if err := json.Unmarshal([]byte(`{
		"Executable":"gam", "Workspace":"work dir", "StateDir":"state", "CredentialsFile":"saved.json",
		"ExtraArgs":["--local-listen","[::1]:4321","--allow-host-desktop","--allow-insecure-http",
		"--docker-scope","demo","--container-runtime","wslc","--image","one","--image","two",
		"--browser-executable","browser path","--browser-origin","https://a.test","--browser-origin","https://b.test",
		"--wslc-session","session","--wslc-workspace-vhd-bytes","67108864","--wslc-allow-unbounded-pids"]
	}`), &legacy); err != nil {
		t.Fatal(err)
	}
	opts, err := optionsFromDaemonConfig(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if !opts.explicit["workspace"] || opts.localOnly || !opts.AllowInsecureHTTP || opts.LocalListen != "[::1]:4321" {
		t.Fatalf("lost service settings: %+v", opts)
	}
	cfg, err := connectServerConfig(opts, legacy.Executable, strings.Repeat("t", 32))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.AllowHostDesktop || cfg.ContainerRuntime != "wslc" || cfg.DockerScope != "demo" || !cfg.WSLCOptions.AllowUnboundedPids || cfg.WSLCOptions.Session != "session" || cfg.WSLCOptions.WorkspaceVHDBytes != 67108864 || !slices.Equal(cfg.AllowedImages, []string{"one", "two"}) || !slices.Equal(cfg.BrowserOrigins, []string{"https://a.test", "https://b.test"}) {
		t.Fatalf("lost backend settings: %+v", cfg)
	}
	opts.pair = "one-time-secret"
	saved := opts.daemonConfig(legacy.Executable, cfg.BrowserExecutable)
	data, err := json.Marshal(saved)
	if err != nil || bytes.Contains(data, []byte("ExtraArgs")) || bytes.Contains(data, []byte(opts.pair)) || bytes.Contains(data, []byte(cfg.Token)) {
		t.Fatalf("unexpected saved service configuration: %s, %v", data, err)
	}
	if got, want := saved.ConnectArgs(), legacy.ConnectArgs(); !slices.Equal(got, want) {
		t.Fatalf("changed service invocation: got %q, want %q", got, want)
	}
}

func TestLocalOnlyDaemonConfigPersistsModeWithoutCredentials(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	state := filepath.Join(root, "state")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	manager, err := daemon.NewManager(daemon.ManagerOptions{GOOS: "linux", HomeDir: root, ConfigHome: filepath.Join(root, "config"), UserConfigDir: filepath.Join(root, "user-config"), Runner: &daemonTestRunner{}})
	if err != nil {
		t.Fatal(err)
	}
	opts, err := parseConnectOptions([]string{"--local-only", "--workspace", workspace, "--state-dir", state}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := runDaemonInstall(context.Background(), &output, opts, manager); err != nil {
		t.Fatal(err)
	}
	saved, err := manager.Config()
	if err != nil || !saved.LocalOnly || strings.Contains(strings.Join(saved.ConnectArgs(), " "), "credentials-file") {
		t.Fatalf("saved local-only config = %+v, %v", saved, err)
	}
	if _, err := os.Stat(filepath.Join(state, "tunnel-credentials.json")); !os.IsNotExist(err) {
		t.Fatalf("local-only daemon touched tunnel credentials: %v", err)
	}
	reloaded, err := optionsFromDaemonConfig(saved)
	if err != nil || !reloaded.localOnly || reloaded.workspace != workspace || reloaded.stateDir != state {
		t.Fatalf("reloaded daemon options = %+v, %v", reloaded, err)
	}
	if !strings.Contains(output.String(), "local-only (tunnel stopped)") {
		t.Fatalf("install result did not disclose local-only mode: %s", output.String())
	}
	if err := runConnectWithManager(context.Background(), []string{"--local-only", "--daemon", "--workspace", workspace, "--state-dir", state}, io.Discard, io.Discard, manager); err != nil {
		t.Fatalf("connect --local-only --daemon: %v", err)
	}
	for _, action := range []string{"start", "stop", "restart"} {
		if err := runDaemonWithManager(context.Background(), []string{action}, io.Discard, io.Discard, manager); err != nil {
			t.Fatalf("daemon %s: %v", action, err)
		}
	}
	opts, err = resolveConnectPathOptions(reloaded)
	if err != nil {
		t.Fatal(err)
	}
	var textStatus bytes.Buffer
	if err := runDaemonStatus(context.Background(), &textStatus, opts, manager); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(textStatus.String(), "credentials: not found") || !strings.Contains(textStatus.String(), "tunnel credentials are not required") {
		t.Fatalf("local-only status misreported credentials: %s", textStatus.String())
	}
	var jsonStatus bytes.Buffer
	if err := runDaemonJSONStatus(context.Background(), &jsonStatus, opts, manager); err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Service struct {
			Installed bool `json:"installed"`
			Running   bool `json:"running"`
		} `json:"service"`
		Runtime struct {
			Available bool `json:"available"`
			Verified  bool `json:"verified"`
		} `json:"runtime"`
		Mode string `json:"mode"`
	}
	if err := json.Unmarshal(jsonStatus.Bytes(), &decoded); err != nil || !decoded.Service.Installed || decoded.Service.Running || decoded.Runtime.Available || decoded.Runtime.Verified || decoded.Mode != "local-only" {
		t.Fatalf("structured status conflated manager/runtime or leaked mode: %+v, %v; %s", decoded, err, jsonStatus.String())
	}
	if strings.Contains(jsonStatus.String(), "tunnelToken") || strings.Contains(jsonStatus.String(), "local-management-token") {
		t.Fatalf("structured status exposed a credential reference: %s", jsonStatus.String())
	}
}

type daemonTestRunner struct{}

func (daemonTestRunner) Run(context.Context, string, ...string) ([]byte, error) { return nil, nil }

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

func TestResolveConnectPathOptionsFallsBackFromHomeContainingStateDir(t *testing.T) {
	home := t.TempDir()
	t.Chdir(home)
	checkConnectWorkspaceFallback(t, home)
}

func TestResolveConnectPathOptionsWithSymlinkedHome(t *testing.T) {
	realHome := t.TempDir()
	home := filepath.Join(t.TempDir(), "home")
	if err := os.Symlink(realHome, home); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("creating a symlink requires Windows privileges: %v", err)
		}
		t.Fatal(err)
	}
	t.Chdir(realHome)
	checkConnectWorkspaceFallback(t, home)
}

func checkConnectWorkspaceFallback(t *testing.T, home string) {
	t.Helper()
	stateDir := filepath.Join(home, "AppData", "Roaming", "gam")
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOME", home)

	opts, err := parseConnectOptions([]string{"--state-dir", stateDir}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if opts.explicit["workspace"] {
		t.Fatal("default workspace should not be marked explicit")
	}
	resolved, err := resolveConnectPathOptions(opts)
	if err != nil {
		t.Fatal(err)
	}
	wantWorkspace, err := absolutePath(filepath.Join(home, "gam-workspace"))
	if err != nil {
		t.Fatal(err)
	}
	if resolved.workspace != wantWorkspace {
		t.Fatalf("fallback workspace = %q, want %q", resolved.workspace, wantWorkspace)
	}
	if info, err := os.Stat(resolved.workspace); err != nil || !info.IsDir() {
		t.Fatalf("fallback workspace was not created: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, "AppData")); !os.IsNotExist(err) {
		t.Fatalf("resolving the workspace should not create state directories: %v", err)
	}

	explicit, err := parseConnectOptions([]string{"--state-dir", stateDir, "--workspace", home}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if !explicit.explicit["workspace"] {
		t.Fatal("explicit --workspace flag was not recorded")
	}
	explicitResolved, err := resolveConnectPathOptions(explicit)
	if err != nil {
		t.Fatal(err)
	}
	wantHome, err := absolutePath(home)
	if err != nil {
		t.Fatal(err)
	}
	if explicitResolved.workspace != wantHome {
		t.Fatalf("explicit workspace was unexpectedly overridden: %q != %q", explicitResolved.workspace, wantHome)
	}
}
