package daemon

import (
	"encoding/json"
	"html"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

func TestDesktopPolicyServiceDefinitions(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "policy $user 100% & me.json")
	c := testConfig(root)
	c.Runtime = &RuntimeOptions{DesktopPolicyFile: path, LocalListen: "127.0.0.1:0"}
	configPath := filepath.Join(root, "private $config.json")
	unit, err := RenderSystemdUnit(c, configPath)
	if err != nil || strings.Contains(string(unit), "--desktop-policy-file") || !strings.Contains(string(unit), systemdQuote(configPath)) {
		t.Fatalf("incorrect systemd config reference %s: %v", unit, err)
	}
	plist, err := RenderLaunchdPlist(c, configPath)
	if err != nil || strings.Contains(string(plist), "--desktop-policy-file") || !strings.Contains(string(plist), html.EscapeString(configPath)) {
		t.Fatalf("incorrect launchd config reference %s: %v", plist, err)
	}
	for _, bad := range []string{"relative.json", path + "\n", path + "\x00"} {
		c.Runtime.DesktopPolicyFile = bad
		if _, err := RenderSystemdUnit(c, configPath); err == nil {
			t.Fatalf("accepted invalid policy argument %q", bad)
		}
	}
}

func TestRejectWorkspaceWritableDaemonDefinitionsWithoutPolicy(t *testing.T) {
	root := t.TempDir()
	c := testConfig(root)
	c.Runtime = &RuntimeOptions{}
	if err := os.Mkdir(c.Workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, options := range []ManagerOptions{
		{GOOS: "windows", UserConfigDir: c.Workspace},
		{GOOS: "linux", UserConfigDir: root, ConfigHome: c.Workspace},
		{GOOS: "darwin", UserConfigDir: root, HomeDir: c.Workspace, UID: "501"},
	} {
		runner := new(fakeRunner)
		options.Runner = runner
		manager, err := NewManager(options)
		if err != nil {
			t.Fatal(err)
		}
		if err := manager.Install(t.Context(), c); err == nil || !strings.Contains(err.Error(), "outside the workspace") || len(runner.calls) != 0 {
			t.Errorf("workspace-writable %s daemon: %v, commands=%d", options.GOOS, err, len(runner.calls))
		}
	}
}

func TestLoadConfigRejectsAmbiguousPolicyAndLegacySettings(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "daemon.json")
	file, err := json.Marshal(filepath.Join(root, "policy.json"))
	if err != nil {
		t.Fatal(err)
	}
	load := func(fields string) (Config, error) {
		t.Helper()
		data := `{"Executable":"gam","Workspace":"work","StateDir":"state","CredentialsFile":"cred",` + fields + `}`
		if err := platform.WritePrivateFile(path, []byte(data)); err != nil {
			t.Fatal(err)
		}
		return LoadConfig(path)
	}
	if _, err := load(`"ExtraArgs":["--allow-host-desktop"]`); err == nil {
		t.Fatal("legacy ExtraArgs configuration was accepted")
	}
	valid := `"runtime":{"DesktopPolicyFile":` + string(file) + `}`
	if c, err := load(valid); err != nil || c.Runtime == nil || c.Runtime.DesktopPolicyFile != filepath.Join(root, "policy.json") {
		t.Fatalf("typed policy path: %+v %v", c, err)
	}
	for _, fields := range []string{
		valid + `,"runtime":{}`, valid + `,"Runtime":null`, valid + `,"ExtraArgs":["--allow-host-desktop"]`,
		`"runtime":{"DesktopPolicyFil":` + string(file) + `}`, `"runtime":{"DesktopPolicyFile":"relative"}`,
		`"runtime":{"DesktopPolicyFile":null}`, `"runtime":{"DesktopPolicyFile":""}`,
		`"runtime":{"DesktopPolicyFile":` + string(file) + `,"desktopPolicyFile":""}`,
		`"runtime":{"DesktopPolicyFile":` + string(file) + `,"DesktopPolicyFile":` + string(file) + `}`,
		`"runtime":{"DesktopPolicyFile":` + string(file) + `,"De\u017FktopPolicyFile":""}`,
		`"runtime":null`, `"runtime":{}} {"runtime":{}`,
	} {
		if _, err := load(fields); err == nil {
			t.Errorf("accepted ambiguous configuration %s", fields)
		}
	}
}
