package daemon

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf16"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/connectstate"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

type commandCall struct {
	executable string
	args       []string
}

type fakeRunner struct {
	calls  []commandCall
	result func(commandCall) ([]byte, error)
}

func (r *fakeRunner) Run(_ context.Context, executable string, args ...string) ([]byte, error) {
	call := commandCall{executable: executable, args: append([]string(nil), args...)}
	r.calls = append(r.calls, call)
	if r.result != nil {
		return r.result(call)
	}
	return nil, nil
}

func testConfig(root string) Config {
	return Config{
		Executable:      filepath.Join(root, "bin", "gam & tools.exe"),
		CredentialsFile: filepath.Join(root, "secret", "tunnel-credentials.json"),
		Workspace:       filepath.Join(root, "trusted workspace"),
		StateDir:        filepath.Join(root, "private state"),
		Runtime:         &RuntimeOptions{BrowserExecutable: `C:\Apps\browser's.exe`, BrowserOrigins: []string{"https://example.com"}},
	}
}

func TestRenderSystemdUnitQuotesPathsAndKeepsDetachedWorkers(t *testing.T) {
	// Render literal unit arguments independently of the test host's path separator.
	c := Config{
		Executable:      `/home/A %service/bin/gam & tools`,
		Workspace:       `/home/A %service/trusted workspace`,
		StateDir:        `/home/A %service/private state`,
		CredentialsFile: `/home/A %service/secret/tunnel-credentials.json`,
		Runtime:         &RuntimeOptions{BrowserExecutable: `/opt/$apps/browser\test`},
	}
	configPath := `/home/A %service/$config/gam.json`
	data, err := RenderSystemdUnit(c, configPath)
	if err != nil {
		t.Fatal(err)
	}
	unit := string(data)
	for _, value := range []string{"ExecStart=", "Restart=on-failure", "RestartSec=5", "KillMode=process", `%%service`, "--config", "daemon", "run"} {
		if !strings.Contains(unit, value) {
			t.Errorf("unit missing %q:\n%s", value, unit)
		}
	}
	if !strings.Contains(unit, `ExecStart="/home/A %%service/bin/gam & tools" "daemon" "run" "--config" "/home/A %%service/$$config/gam.json"`) ||
		strings.Contains(unit, "--workspace") || strings.Contains(unit, "--browser-executable") || strings.Contains(unit, "credentials-file") {
		t.Fatalf("systemd must execute only the quoted private-config command:\n%s", unit)
	}
}

func TestRenderLaunchdPlistIsValidAndEscaped(t *testing.T) {
	c := testConfig(filepath.Join(t.TempDir(), `a<&'"`))
	configPath := filepath.Join(t.TempDir(), "private & config.json")
	data, err := RenderLaunchdPlist(c, configPath)
	if err != nil {
		t.Fatal(err)
	}
	var plist struct {
		Dict struct {
			Keys []string `xml:"key"`
			Args []string `xml:"array>string"`
		} `xml:"dict"`
	}
	if err := xml.Unmarshal(data, &plist); err != nil {
		t.Fatalf("invalid plist XML: %v\n%s", err, data)
	}
	text := string(data)
	for _, value := range []string{LaunchdLabel, "ProgramArguments", "RunAtLoad", "KeepAlive", "StandardOutPath", "StandardErrorPath", "gam-connect.log", "&lt;", "&amp;"} {
		if !strings.Contains(text, value) {
			t.Errorf("plist missing %q:\n%s", value, text)
		}
	}
	if !reflect.DeepEqual(plist.Dict.Args, append([]string{c.Executable}, serviceArgs(configPath)...)) {
		t.Fatalf("launchd argv = %q", plist.Dict.Args)
	}
	if len(plist.Dict.Keys) == 0 {
		t.Fatal("plist dictionary has no keys")
	}
}

func TestQuoteWindowsArgumentEscapesTrailingBackslashes(t *testing.T) {
	if got, want := quoteWindowsArgument(`C:\Users\operator & team\\`), `"C:\Users\operator & team\\\\"`; got != want {
		t.Fatalf("quoted argument = %q, want %q", got, want)
	}
}

func installedConfig(t *testing.T, root string) Config {
	t.Helper()
	c := testConfig(root)
	if err := os.MkdirAll(c.Workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestManagerLinuxInstallInspectAndUninstall(t *testing.T) {
	root := t.TempDir()
	runner := &fakeRunner{result: func(call commandCall) ([]byte, error) {
		if reflect.DeepEqual(call.args, []string{"--user", "is-active", LinuxUnitName}) {
			return []byte("active\n"), nil
		}
		return nil, nil
	}}
	manager, err := NewManager(ManagerOptions{GOOS: "linux", HomeDir: root, ConfigHome: filepath.Join(root, ".config"), UserConfigDir: filepath.Join(root, ".local", "share"), Runner: runner})
	if err != nil {
		t.Fatal(err)
	}
	c := installedConfig(t, root)
	if err := manager.Install(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, ".config", "systemd", "user", LinuxUnitName)
	if err := platform.CheckPrivateDir(filepath.Dir(path)); err != nil {
		t.Fatalf("unit directory is not private: %v", err)
	}
	status, err := manager.Inspect(context.Background())
	if err != nil || !status.Installed || !status.Running || status.Config == nil || status.Config.Workspace != c.Workspace || status.LogPath != c.LogPath() {
		t.Fatalf("status = %+v, %v", status, err)
	}
	if len(runner.calls) < 3 || !reflect.DeepEqual(runner.calls[0].args, []string{"--user", "daemon-reload"}) || !reflect.DeepEqual(runner.calls[1].args, []string{"--user", "enable", "--now", LinuxUnitName}) {
		t.Fatalf("install commands = %+v", runner.calls)
	}
	if err := manager.Uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unit remains installed: %v", err)
	}
	if _, err := manager.Config(); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("daemon config remains after uninstall: %v", err)
	}
	if _, err := os.Stat(filepath.Join(c.StateDir, "tunnel-credentials.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("uninstall unexpectedly changed credential path: %v", err)
	}
}

func TestManagerLaunchdIgnoresNotLoadedAndUsesPerUserDomain(t *testing.T) {
	root := t.TempDir()
	runner := &fakeRunner{result: func(call commandCall) ([]byte, error) {
		if call.executable == "launchctl" && call.args[0] == "bootout" {
			return []byte("Could not find service\n"), errors.New("not loaded")
		}
		return nil, nil
	}}
	manager, err := NewManager(ManagerOptions{GOOS: "darwin", HomeDir: root, UserConfigDir: filepath.Join(root, ".config"), UID: "501", Runner: runner})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Install(context.Background(), installedConfig(t, root)); err != nil {
		t.Fatal(err)
	}
	plist := filepath.Join(root, "Library", "LaunchAgents", LaunchdLabel+".plist")
	if !fileExists(plist) {
		t.Fatal("launch agent plist was not written")
	}
	if !reflect.DeepEqual(runner.calls[0].args, []string{"bootout", "gui/501/" + LaunchdLabel}) || !reflect.DeepEqual(runner.calls[1].args[:2], []string{"bootstrap", "gui/501"}) {
		t.Fatalf("launchctl calls = %+v", runner.calls)
	}
	if err := manager.Uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestManagerWindowsUsesEncodedPowerShellAndLongTaskAction(t *testing.T) {
	root := t.TempDir()
	runner := &fakeRunner{result: func(call commandCall) ([]byte, error) {
		if len(call.args) > 0 && call.args[len(call.args)-1] == windowsTaskStateCommand {
			return []byte("missing"), nil
		}
		return nil, nil
	}}
	manager, err := NewManager(ManagerOptions{GOOS: "windows", HomeDir: root, UserConfigDir: filepath.Join(root, "config"), Runner: runner})
	if err != nil {
		t.Fatal(err)
	}
	c := installedConfig(t, filepath.Join(root, "long path"))
	if err := manager.Install(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if len(runner.calls) != 2 || runner.calls[1].executable != "powershell.exe" || runner.calls[1].args[3] != "-EncodedCommand" {
		t.Fatalf("Windows task registration = %+v", runner.calls)
	}
	script, err := decodePowerShell(runner.calls[1].args[4])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, "Register-ScheduledTask") || !strings.Contains(script, "Start-ScheduledTask") || !strings.Contains(script, "-RunLevel Limited") || !strings.Contains(script, "-RestartCount 999") || !strings.Contains(script, "daemon run --config") {
		t.Fatalf("task registration script is incomplete:\n%s", script)
	}
	if strings.Contains(script, "New-Object System.Diagnostics.ProcessStartInfo") {
		t.Fatal("Windows task launches GAM through an unmanaged wrapper child")
	}
	if err := manager.Uninstall(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestManagerLinuxStartStopRestartUseSavedManagedService(t *testing.T) {
	root := t.TempDir()
	runner := &fakeRunner{result: func(call commandCall) ([]byte, error) {
		if reflect.DeepEqual(call.args, []string{"--user", "is-active", LinuxUnitName}) {
			return []byte("active\n"), nil
		}
		return nil, nil
	}}
	manager, err := NewManager(ManagerOptions{GOOS: "linux", HomeDir: root, ConfigHome: filepath.Join(root, ".config"), UserConfigDir: filepath.Join(root, ".user-config"), Runner: runner})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Install(context.Background(), installedConfig(t, root)); err != nil {
		t.Fatal(err)
	}
	runner.calls = nil
	if err := manager.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(runner.calls, []commandCall{{executable: "systemctl", args: []string{"--user", "start", LinuxUnitName}}}) {
		t.Fatalf("start commands = %+v", runner.calls)
	}
	runner.calls = nil
	if err := manager.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(runner.calls, []commandCall{{executable: "systemctl", args: []string{"--user", "stop", LinuxUnitName}}}) {
		t.Fatalf("stop commands = %+v", runner.calls)
	}
	runner.calls = nil
	if err := manager.Restart(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := []commandCall{
		{executable: "systemctl", args: []string{"--user", "stop", LinuxUnitName}},
		{executable: "systemctl", args: []string{"--user", "start", LinuxUnitName}},
	}
	if !reflect.DeepEqual(runner.calls, want) {
		t.Fatalf("restart commands = %+v, want %+v", runner.calls, want)
	}
	if _, err := manager.Config(); err != nil {
		t.Fatalf("control unexpectedly removed saved config: %v", err)
	}
}

func TestManagerLaunchdStartStopUsePerUserDomain(t *testing.T) {
	root := t.TempDir()
	runner := &fakeRunner{result: func(call commandCall) ([]byte, error) {
		if call.executable == "launchctl" && call.args[0] == "print" {
			return nil, nil
		}
		return nil, nil
	}}
	manager, err := NewManager(ManagerOptions{GOOS: "darwin", HomeDir: root, UserConfigDir: filepath.Join(root, ".config"), UID: "501", Runner: runner})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Install(context.Background(), installedConfig(t, root)); err != nil {
		t.Fatal(err)
	}
	runner.calls = nil
	if err := manager.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(runner.calls, []commandCall{{executable: "launchctl", args: []string{"print", "gui/501/" + LaunchdLabel}}, {executable: "launchctl", args: []string{"kickstart", "gui/501/" + LaunchdLabel}}}) {
		t.Fatalf("launchd start calls = %+v", runner.calls)
	}
	runner.calls = nil
	if err := manager.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(runner.calls, []commandCall{{executable: "launchctl", args: []string{"bootout", "gui/501/" + LaunchdLabel}}}) {
		t.Fatalf("launchd stop calls = %+v", runner.calls)
	}
}

func TestManagerWindowsControlsOnlyDirectManagedGAMTask(t *testing.T) {
	root := t.TempDir()
	stateDir := filepath.Join(root, "private-state")
	if err := platform.MkdirAllPrivate(stateDir); err != nil {
		t.Fatal(err)
	}
	runtimeState := connectstate.New(stateDir)
	if err := runtimeState.Start(strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	shutdownRequested := atomic.Bool{}
	shutdown := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+strings.Repeat("a", 64) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/v1/management/status" {
			if err := json.NewEncoder(w).Encode(runtimeState.Snapshot()); err != nil {
				t.Error(err)
			}
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/management/shutdown" {
			http.NotFound(w, r)
			return
		}
		shutdownRequested.Store(true)
		w.WriteHeader(http.StatusAccepted)
	}))
	defer shutdown.Close()
	if err := runtimeState.SetLocalAPI(strings.TrimPrefix(shutdown.URL, "http://")); err != nil {
		t.Fatal(err)
	}
	c := Config{Executable: filepath.Join(root, "gam.exe"), Workspace: filepath.Join(root, "workspace"), StateDir: stateDir, LocalOnly: true, Runtime: &RuntimeOptions{LocalListen: "127.0.0.1:0"}}
	if err := os.MkdirAll(c.Workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	stateQueries := 0
	runner := &fakeRunner{result: func(call commandCall) ([]byte, error) {
		if len(call.args) > 0 && call.args[len(call.args)-1] == windowsTaskActionCommand {
			data, err := json.Marshal(struct{ Execute, Arguments string }{c.Executable, windowsServiceArguments(filepath.Join(root, "config", "gam", "daemon.json"))})
			return data, err
		}
		if len(call.args) > 0 && call.args[len(call.args)-1] == windowsTaskStateCommand {
			stateQueries++
			if stateQueries == 1 {
				return []byte("missing"), nil
			}
			if stateQueries == 2 {
				return []byte("Running"), nil
			}
			return []byte("Ready"), nil
		}
		return nil, nil
	}}
	manager, err := NewManager(ManagerOptions{GOOS: "windows", HomeDir: root, UserConfigDir: filepath.Join(root, "config"), Runner: runner})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Install(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	runner.calls = nil
	if err := manager.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := runner.calls[len(runner.calls)-1]; got.executable != "schtasks.exe" || !reflect.DeepEqual(got.args, []string{"/Run", "/TN", WindowsTask}) {
		t.Fatalf("Windows start did not target GAM task: %+v", runner.calls)
	}
	runner.calls = nil
	if err := manager.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, call := range runner.calls {
		if call.executable == "schtasks.exe" && len(call.args) > 0 && call.args[0] == "/End" {
			t.Fatalf("Windows stop forcibly ended the task instead of requesting shutdown: %+v", runner.calls)
		}
	}
	if len(runner.calls) < 4 || runner.calls[2].args[len(runner.calls[2].args)-1] != windowsDisableTaskCommand || !shutdownRequested.Load() {
		t.Fatalf("Windows stop did not disable only the saved task and request graceful shutdown: %+v", runner.calls)
	}
	if _, err := manager.Config(); err != nil {
		t.Fatalf("Windows control removed saved config: %v", err)
	}
	if err := runtimeState.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestManagerWindowsRefusesUnverifiedLegacyChildTaskReplacement(t *testing.T) {
	root := t.TempDir()
	manager, err := NewManager(ManagerOptions{GOOS: "windows", HomeDir: root, UserConfigDir: filepath.Join(root, "config"), Runner: &fakeRunner{result: func(call commandCall) ([]byte, error) {
		switch call.args[len(call.args)-1] {
		case windowsTaskStateCommand:
			return []byte("Running"), nil
		case windowsTaskActionCommand:
			return []byte(`{"Execute":"powershell.exe","Arguments":"legacy wrapper"}`), nil
		default:
			return nil, nil
		}
	}}})
	if err != nil {
		t.Fatal(err)
	}
	previous := installedConfig(t, root)
	if err := manager.saveConfig(previous); err != nil {
		t.Fatal(err)
	}
	wanted := previous
	wanted.LocalOnly = true
	err = manager.Install(context.Background(), wanted)
	if err == nil || !strings.Contains(err.Error(), "legacy Windows wrapper") {
		t.Fatalf("replacement claimed an unsafe wrapper was controlled: %v", err)
	}
	saved, err := manager.Config()
	if err != nil || saved.LocalOnly {
		t.Fatalf("failed replacement overwrote previous config: %+v %v", saved, err)
	}
}

func decodePowerShell(value string) (string, error) {
	data, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return "", err
	}
	if len(data)%2 != 0 {
		return "", errors.New("invalid UTF-16 command")
	}
	words := make([]uint16, len(data)/2)
	for i := range words {
		words[i] = uint16(data[2*i]) | uint16(data[2*i+1])<<8
	}
	return string(utf16.Decode(words)), nil
}
