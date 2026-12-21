package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/daemon"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

func TestMobilePolicyServeAndConnectFlags(t *testing.T) {
	t.Chdir(t.TempDir())
	policy := filepath.Join("private", "mobile policy.json")
	jar := filepath.Join("bin", "gam-android-agent.jar")
	guestDir := filepath.Join("bin", "android guest")
	emulator := filepath.Join("bin", "emulator")
	wantPolicy, err := filepath.Abs(policy)
	if err != nil {
		t.Fatal(err)
	}
	wantJAR, err := filepath.Abs(jar)
	if err != nil {
		t.Fatal(err)
	}
	wantGuestDir, err := filepath.Abs(guestDir)
	if err != nil {
		t.Fatal(err)
	}
	valid := []string{
		"--disable-browser", "--allow-android",
		"--mobile-policy-file", policy,
		"--adb-executable", "/usr/bin/adb",
		"--android-agent-jar", jar,
		"--android-guest-dir", guestDir, "--emulator-executable", emulator,
		"--allow-android-root", "--allow-android-device-owner", "--allow-android-insecure-tcp",
		"--allow-android-virtual-display", "--allow-android-sandbox",
	}
	serve, err := parseServeOptions(valid, io.Discard)
	if err != nil {
		t.Fatalf("valid serve args failed: %v", err)
	}
	if !serve.config.AllowAndroid || serve.config.MobilePolicyFile != wantPolicy || serve.config.AndroidAgentJAR != wantJAR ||
		serve.config.AndroidGuestDir != wantGuestDir || serve.config.EmulatorExecutable != emulator ||
		serve.config.ADBExecutable != "/usr/bin/adb" || !serve.config.AllowAndroidRoot || !serve.config.AllowAndroidDeviceOwner ||
		!serve.config.AllowAndroidInsecureTCP || !serve.config.AllowAndroidVirtualDisplay || !serve.config.AllowAndroidSandbox {
		t.Fatalf("unexpected serve config: %+v", serve.config)
	}
	conn, err := parseConnectOptions(valid, io.Discard)
	if err != nil {
		t.Fatalf("valid connect args failed: %v", err)
	}
	cfg, err := connectServerConfig(conn, "worker", strings.Repeat("t", 32))
	if err != nil || !cfg.AllowAndroid || cfg.MobilePolicyFile != wantPolicy || cfg.AndroidAgentJAR != wantJAR ||
		cfg.AndroidGuestDir != wantGuestDir || cfg.EmulatorExecutable != emulator || !cfg.AllowAndroidVirtualDisplay || !cfg.AllowAndroidSandbox {
		t.Fatalf("unexpected connect config: %+v %v", cfg, err)
	}
	for _, invalid := range [][]string{
		{"--allow-android"},
		{"--allow-android", "--mobile-policy-file="},
		{"--allow-android", "--mobile-policy-file", "   "},
		{"--allow-android", "--mobile-policy-file", "\nbad"},
		{"--allow-android", "--mobile-policy-file", policy, "--mobile-policy-file="},
		{"--allow-android-root"},
		{"--allow-android-device-owner"},
		{"--allow-android-insecure-tcp"},
		{"--allow-android-virtual-display"},
		{"--allow-android-sandbox"},
		{"--adb-executable", "/usr/bin/adb"},
		{"--android-agent-jar", jar},
		{"--android-guest-dir", guestDir},
		{"--emulator-executable", emulator},
		{"--mobile-policy-file", policy},
	} {
		if _, err := parseServeOptions(invalid, io.Discard); err == nil {
			t.Errorf("invalid serve arguments accepted: %q", invalid)
		}
		if _, err := parseConnectOptions(invalid, io.Discard); err == nil {
			t.Errorf("invalid connect arguments accepted: %q", invalid)
		}
	}
}

func TestMobilePolicyDaemonRetention(t *testing.T) {
	root := t.TempDir()
	manager, err := daemon.NewManager(daemon.ManagerOptions{
		GOOS: "linux", HomeDir: root, UserConfigDir: root, ConfigHome: root, Runner: daemonTestRunner{},
	})
	if err != nil {
		t.Fatal(err)
	}
	policy := filepath.Join(root, "private", "mobile-policy.json")
	if err := platform.WritePrivateFile(policy, []byte(`{"version":1,"devices":[]}`)); err != nil {
		t.Fatal(err)
	}
	jar := filepath.Join(root, "gam-android-agent.jar")
	if err := os.WriteFile(jar, []byte("fake-jar"), 0o600); err != nil {
		t.Fatal(err)
	}
	adb, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	base := []string{"--local-only", "--disable-browser", "--workspace", t.TempDir(), "--state-dir", filepath.Join(root, "state")}
	guestDir := filepath.Join(root, "android guest")
	emulator := filepath.Join(root, "emulator")
	install := append(append([]string(nil), base...), "--daemon", "--allow-android", "--mobile-policy-file", policy, "--adb-executable", adb, "--android-agent-jar", jar, "--android-guest-dir", guestDir, "--emulator-executable", emulator, "--allow-android-virtual-display", "--allow-android-sandbox")
	if err := runConnectWithManager(t.Context(), install, io.Discard, io.Discard, manager); err != nil {
		t.Fatal(err)
	}
	// Partial daemon install retains saved MobilePolicyFile and Android flags.
	if err := runDaemonWithManager(t.Context(), []string{"install", "--local-listen", "127.0.0.1:0"}, io.Discard, io.Discard, manager); err != nil {
		t.Fatal(err)
	}
	saved, err := manager.Config()
	if err != nil || saved.Runtime == nil || !saved.Runtime.AllowAndroid || saved.Runtime.MobilePolicyFile != policy ||
		saved.Runtime.AndroidGuestDir != guestDir || saved.Runtime.EmulatorExecutable != emulator ||
		!saved.Runtime.AllowAndroidVirtualDisplay || !saved.Runtime.AllowAndroidSandbox {
		t.Fatalf("partial install dropped mobile policy: %+v %v", saved, err)
	}
	// Full reinstall with --allow-android retains saved MobilePolicyFile.
	if err := runDaemonWithManager(t.Context(), append(append([]string{"install"}, base...), "--allow-android", "--adb-executable", adb, "--android-agent-jar", jar, "--android-guest-dir", guestDir, "--emulator-executable", emulator, "--allow-android-virtual-display", "--allow-android-sandbox"), io.Discard, io.Discard, manager); err != nil {
		t.Fatal(err)
	}
	saved, err = manager.Config()
	if err != nil || saved.Runtime == nil || saved.Runtime.MobilePolicyFile != policy ||
		saved.Runtime.AndroidGuestDir != guestDir || saved.Runtime.EmulatorExecutable != emulator ||
		!saved.Runtime.AllowAndroidVirtualDisplay || !saved.Runtime.AllowAndroidSandbox {
		t.Fatalf("full reinstall dropped mobile policy: %+v %v", saved, err)
	}
	overrideGuestDir := filepath.Join(root, "override guest")
	overrideEmulator := filepath.Join(root, "override-emulator")
	override := append(append([]string{"install"}, base...), "--allow-android", "--adb-executable", adb, "--android-agent-jar", jar, "--android-guest-dir", overrideGuestDir, "--emulator-executable", overrideEmulator, "--allow-android-virtual-display=false", "--allow-android-sandbox=false")
	if err := runDaemonWithManager(t.Context(), override, io.Discard, io.Discard, manager); err != nil {
		t.Fatal(err)
	}
	saved, err = manager.Config()
	if err != nil || saved.Runtime == nil || saved.Runtime.AndroidGuestDir != overrideGuestDir ||
		saved.Runtime.EmulatorExecutable != overrideEmulator || saved.Runtime.AllowAndroidVirtualDisplay || saved.Runtime.AllowAndroidSandbox {
		t.Fatalf("Android flag overrides were not retained: %+v %v", saved, err)
	}
	// Supplying workspace/state paths is still a partial update.
	if err := runDaemonWithManager(t.Context(), append([]string{"install"}, base...), io.Discard, io.Discard, manager); err != nil {
		t.Fatal(err)
	}
	saved, err = manager.Config()
	if err != nil || saved.Runtime == nil || !saved.Runtime.AllowAndroid || saved.Runtime.MobilePolicyFile != policy || saved.Runtime.AndroidGuestDir != overrideGuestDir || saved.Runtime.AllowAndroidSandbox {
		t.Fatalf("implicit reset on reinstall: %+v %v", saved, err)
	}
	// Explicit clearing succeeds when --allow-android=false is passed.
	if err := runDaemonWithManager(t.Context(), []string{"install", "--allow-android=false", "--mobile-policy-file=", "--adb-executable=", "--android-agent-jar=", "--android-guest-dir=", "--emulator-executable=", "--allow-android-virtual-display=false", "--allow-android-sandbox=false"}, io.Discard, io.Discard, manager); err != nil {
		t.Fatal(err)
	}
	saved, err = manager.Config()
	if err != nil || saved.Runtime == nil || saved.Runtime.AllowAndroid || saved.Runtime.MobilePolicyFile != "" ||
		saved.Runtime.AndroidGuestDir != "" || saved.Runtime.EmulatorExecutable != "" ||
		saved.Runtime.AllowAndroidVirtualDisplay || saved.Runtime.AllowAndroidSandbox {
		t.Fatalf("explicit clear failed: %+v %v", saved, err)
	}
}
