package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

func TestMobilePolicyRuntimeArgsAndValidation(t *testing.T) {
	root := t.TempDir()
	policy := filepath.Join(root, "mobile policy.json")
	jar := filepath.Join(root, "gam-android-agent.jar")
	c := testConfig(root)
	c.ExtraArgs = nil
	c.Runtime = &RuntimeOptions{
		LocalListen:             "127.0.0.1:0",
		AllowAndroid:            true,
		ADBExecutable:           "/usr/bin/adb",
		AndroidAgentJAR:         jar,
		MobilePolicyFile:        policy,
		AllowAndroidRoot:        true,
		AllowAndroidDeviceOwner: true,
		AllowAndroidInsecureTCP: true,
	}
	args := c.ConnectArgs()
	for _, want := range []string{
		"--allow-android", "--adb-executable", "/usr/bin/adb",
		"--android-agent-jar", jar, "--mobile-policy-file", policy,
		"--allow-android-root", "--allow-android-device-owner", "--allow-android-insecure-tcp",
	} {
		if !slices.Contains(args, want) {
			t.Errorf("missing %q in connect args %q", want, args)
		}
	}
	for _, bad := range []string{"relative.json", policy + "\n", policy + "\x00"} {
		c.Runtime.MobilePolicyFile = bad
		if _, err := RenderSystemdUnit(c); err == nil {
			t.Errorf("accepted invalid mobile policy path %q", bad)
		}
	}
}

func TestLoadConfigRejectsAmbiguousMobilePolicy(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "daemon.json")
	file, err := json.Marshal(filepath.Join(root, "mobile-policy.json"))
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
	valid := `"runtime":{"AllowAndroid":true,"MobilePolicyFile":` + string(file) + `}`
	if c, err := load(valid); err != nil || c.Runtime == nil || c.Runtime.MobilePolicyFile != filepath.Join(root, "mobile-policy.json") {
		t.Fatalf("valid mobile policy config: %+v %v", c, err)
	}
	for _, fields := range []string{
		`"runtime":{"MobilePolicyFile":"relative"}`,
		`"runtime":{"MobilePolicyFile":null}`,
		`"runtime":{"MobilePolicyFile":""}`,
		`"runtime":{"mobilePolicyFile":` + string(file) + `}`,
		`"runtime":{"MobilePolicyFile":` + string(file) + `,"mobilePolicyFile":""}`,
		`"runtime":{"MobilePolicyFile":` + string(file) + `,"MobilePolicyFile":` + string(file) + `}`,
	} {
		if _, err := load(fields); err == nil {
			t.Errorf("accepted ambiguous mobile policy config: %s", fields)
		}
	}
}

func TestMobilePolicyRejectsWorkspaceWritableDaemonDefinitions(t *testing.T) {
	root := t.TempDir()
	c := testConfig(root)
	c.ExtraArgs = nil
	c.Runtime = &RuntimeOptions{MobilePolicyFile: filepath.Join(root, "private", "mobile.json")}
	if err := os.Mkdir(c.Workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	runner := new(fakeRunner)
	manager, err := NewManager(ManagerOptions{GOOS: "linux", UserConfigDir: root, ConfigHome: c.Workspace, Runner: runner})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Install(t.Context(), c); err == nil || !strings.Contains(err.Error(), "outside the workspace") || len(runner.calls) != 0 {
		t.Fatalf("workspace-writable daemon with mobile policy: %v calls=%d", err, len(runner.calls))
	}
}
