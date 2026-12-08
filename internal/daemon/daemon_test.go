package daemon

import (
	"context"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf16"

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
		ExtraArgs:       []string{"--browser-executable", `C:\Apps\browser's.exe`, "--browser-origin", "https://example.com"},
	}
}

func TestRenderSystemdUnitQuotesPathsAndKeepsDetachedWorkers(t *testing.T) {
	c := testConfig(`C:\Users\A %service`)
	data, err := RenderSystemdUnit(c)
	if err != nil {
		t.Fatal(err)
	}
	unit := string(data)
	for _, value := range []string{"ExecStart=", "Restart=on-failure", "RestartSec=5", "KillMode=process", `%%service`, "--credentials-file", "--workspace", "--state-dir", "--browser-executable"} {
		if !strings.Contains(unit, value) {
			t.Errorf("unit missing %q:\n%s", value, unit)
		}
	}
	if !strings.Contains(unit, `"C:\\Users\\A %%service\\bin\\gam & tools.exe"`) || !strings.Contains(unit, `"C:\\Users\\A %%service\\trusted workspace"`) {
		t.Fatalf("systemd path with spaces/metacharacters was not quoted:\n%s", unit)
	}
}

func TestRenderLaunchdPlistIsValidAndEscaped(t *testing.T) {
	c := testConfig(filepath.Join(t.TempDir(), `a<&'"`))
	data, err := RenderLaunchdPlist(c)
	if err != nil {
		t.Fatal(err)
	}
	var plist struct {
		Dict struct {
			Keys []string `xml:"key"`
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
	if len(plist.Dict.Keys) == 0 {
		t.Fatal("plist dictionary has no keys")
	}
}

func TestRenderWindowsWrapperQuotesArgumentsWithoutShell(t *testing.T) {
	c := testConfig(`C:\Users\operator & team`)
	data, err := RenderWindowsWrapper(c)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, value := range []string{"ProcessStartInfo", "C:\\Users\\operator & team", "browser''s.exe", "https://example.com", "WaitForExit", "exit $process.ExitCode"} {
		if !strings.Contains(text, value) {
			t.Errorf("wrapper missing %q:\n%s", value, text)
		}
	}
	if strings.Contains(text, "Invoke-Expression") || strings.Contains(text, "iex ") {
		t.Fatal("wrapper interpolates a shell command")
	}
	if !strings.Contains(quoteWindowsArgument(`a\\`), `a\\\\`) {
		t.Fatal("Windows argument quoting did not escape trailing backslashes")
	}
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
	c := testConfig(root)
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
	if err := manager.Install(context.Background(), testConfig(root)); err != nil {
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
	c := testConfig(filepath.Join(root, "long path"))
	if err := manager.Install(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	if len(runner.calls) != 1 || runner.calls[0].executable != "powershell.exe" || runner.calls[0].args[3] != "-EncodedCommand" {
		t.Fatalf("Windows task registration = %+v", runner.calls)
	}
	script, err := decodePowerShell(runner.calls[0].args[4])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(script, "Register-ScheduledTask") || !strings.Contains(script, "Start-ScheduledTask") || !strings.Contains(script, "-RunLevel Limited") || !strings.Contains(script, "-RestartCount 999") {
		t.Fatalf("task registration script is incomplete:\n%s", script)
	}
	if !fileExists(filepath.Join(c.StateDir, "run-gam-connect.ps1")) {
		t.Fatal("private Windows launcher was not created")
	}
	if err := manager.Uninstall(context.Background()); err != nil {
		t.Fatal(err)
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
