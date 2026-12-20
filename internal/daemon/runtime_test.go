package daemon

import (
	"reflect"
	"testing"
)

func TestRuntimeOptionsAppendArgs(t *testing.T) {
	t.Run("all runtime features", func(t *testing.T) {
		options := RuntimeOptions{
			LocalListen:                "127.0.0.1:8080",
			AllowHostDesktop:           true,
			DesktopPolicyFile:          "/private/desktop.json",
			AllowAndroid:               true,
			ADBExecutable:              "/bin/adb",
			AndroidAgentJAR:            "/opt/agent.jar",
			AndroidGuestDir:            "/opt/guest",
			EmulatorExecutable:         "/bin/emulator",
			MobilePolicyFile:           "/private/mobile.json",
			AllowAndroidRoot:           true,
			AllowAndroidDeviceOwner:    true,
			AllowAndroidInsecureTCP:    true,
			AllowAndroidVirtualDisplay: true,
			AllowAndroidSandbox:        true,
			AllowInsecureHTTP:          true,
			ContainerRuntime:           "docker",
			DockerScope:                "user",
			DockerHost:                 "unix:///run/docker.sock",
			AllowedImages:              []string{"gam-guest:one", "gam-guest:two"},
			BrowserExecutable:          "/bin/chrome",
			BrowserOrigins:             []string{"https://one.example", "https://two.example"},
			WSLCSession:                "Ubuntu",
			WSLCWorkspaceVHDBytes:      4096,
			WSLCAllowUnboundedPids:     true,
		}
		got := options.appendArgs([]string{"connect"})
		want := []string{
			"connect", "--local-listen", "127.0.0.1:8080",
			"--allow-host-desktop", "--desktop-policy-file", "/private/desktop.json",
			"--allow-android", "--adb-executable", "/bin/adb", "--android-agent-jar", "/opt/agent.jar",
			"--mobile-policy-file", "/private/mobile.json", "--android-guest-dir", "/opt/guest",
			"--emulator-executable", "/bin/emulator", "--allow-android-root", "--allow-android-device-owner",
			"--allow-android-insecure-tcp", "--allow-android-virtual-display", "--allow-android-sandbox",
			"--allow-insecure-http", "--docker-scope", "user", "--container-runtime", "docker",
			"--docker-host", "unix:///run/docker.sock", "--image", "gam-guest:one", "--image", "gam-guest:two",
			"--browser-executable", "/bin/chrome", "--browser-origin", "https://one.example",
			"--browser-origin", "https://two.example", "--wslc-session", "Ubuntu",
			"--wslc-workspace-vhd-bytes", "4096", "--wslc-allow-unbounded-pids",
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("appendArgs() = %#v, want %#v", got, want)
		}
	})

	t.Run("disable browser and omit android guest paths without android", func(t *testing.T) {
		options := RuntimeOptions{
			LocalListen:        "127.0.0.1:0",
			AllowAndroidRoot:   true,
			AndroidGuestDir:    "/opt/ignored-guest",
			EmulatorExecutable: "/bin/ignored-emulator",
			DisableBrowser:     true,
		}
		got := options.appendArgs(nil)
		want := []string{"--local-listen", "127.0.0.1:0", "--allow-android-root", "--disable-browser"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("appendArgs() = %#v, want %#v", got, want)
		}
	})
}
