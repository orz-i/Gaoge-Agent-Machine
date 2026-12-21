package daemon

import (
	"path/filepath"
	"reflect"
	"testing"
)

// A newly added runtime setting must not need a second argv encoder.
func TestManagedRuntimeConfigRoundTrip(t *testing.T) {
	root := t.TempDir()
	manager, err := NewManager(ManagerOptions{GOOS: "linux", HomeDir: root, UserConfigDir: root, ConfigHome: root, Runner: &fakeRunner{}})
	if err != nil {
		t.Fatal(err)
	}
	c := testConfig(root)
	c.Runtime = &RuntimeOptions{
		LocalListen: "127.0.0.1:7423", AllowInsecureHTTP: true, AllowHostDesktop: true,
		DesktopPolicyFile: filepath.Join(root, "desktop.json"), AllowAndroid: true, ADBExecutable: "adb",
		AndroidAgentJAR: "agent.jar", AndroidGuestDir: "guest", EmulatorExecutable: "emulator",
		MobilePolicyFile: filepath.Join(root, "mobile.json"), AllowAndroidRoot: true, AllowAndroidDeviceOwner: true,
		AllowAndroidInsecureTCP: true, AllowAndroidVirtualDisplay: true, AllowAndroidSandbox: true,
		ContainerRuntime: "wslc", DockerScope: "scope", AllowedImages: []string{"img1", "img2"}, DockerHost: "host",
		BrowserExecutable: "browser", BrowserOrigins: []string{"https://first.test", "https://second.test"},
		WSLCSession: "guest", WSLCWorkspaceVHDBytes: 12345678, WSLCAllowUnboundedPids: true,
	}
	if err := manager.saveConfig(c); err != nil {
		t.Fatal(err)
	}
	got, err := LoadConfig(serviceArgs(manager.configPath())[3])
	if err != nil || !reflect.DeepEqual(c, got) {
		t.Fatalf("saved service config mismatch: %+v %v", got, err)
	}
}
