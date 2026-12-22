package main

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/daemon"
)

func TestDaemonInstallOverridesOnlyExplicitFields(t *testing.T) {
	root, ws := t.TempDir(), t.TempDir()
	manager, err := daemon.NewManager(daemon.ManagerOptions{GOOS: "linux", HomeDir: root, ConfigHome: root, UserConfigDir: root, Runner: daemonTestRunner{}})
	if err != nil {
		t.Fatal(err)
	}
	credential := filepath.Join(root, "credentials.json")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg := daemon.Config{
		Executable: exe, Workspace: ws, StateDir: filepath.Join(root, "state"), CredentialsFile: credential, LocalOnly: true,
		Runtime: &daemon.RuntimeOptions{
			LocalListen: "127.0.0.1:44001", ContainerRuntime: "docker", DockerScope: "private-scope", DockerHost: "upstream", AllowedImages: []string{"image-a", "image-b"},
			BrowserExecutable: exe, BrowserOrigins: []string{"https://old.test"}, AllowInsecureHTTP: true,
		},
	}
	if err := manager.Install(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	freshWorkspace := t.TempDir()
	opts, _, err := loadDaemonRuntimeOptions("install", []string{
		"--workspace", freshWorkspace, "--image", "new-a", "--image", "new-b,new-c",
		"--docker-host=", "--allow-insecure-http=false", "--browser-origin=",
	}, io.Discard, &manager)
	if err != nil {
		t.Fatal(err)
	}
	if opts.workspace != freshWorkspace || opts.stateDir != cfg.StateDir || opts.credentialsFile != credential || opts.LocalListen != cfg.Runtime.LocalListen || !opts.localOnly ||
		opts.DockerScope != cfg.Runtime.DockerScope || opts.DockerHost != "" || opts.AllowInsecureHTTP || opts.BrowserExecutable != exe || len(opts.BrowserOrigins) != 0 ||
		!reflect.DeepEqual(opts.AllowedImages, []string{"new-a", "new-b", "new-c"}) {
		t.Fatalf("partial install produced %+v", opts)
	}
	// Conflicts with retained settings fail before replacing the service.
	for _, args := range [][]string{{"--disable-browser"}, {"--docker-scope="}, {"--image=", "--image", "new"}} {
		if _, _, err = loadDaemonRuntimeOptions("install", args, io.Discard, &manager); err == nil {
			t.Fatalf("invalid merged options accepted: %v", args)
		}
	}
	if err = runConnectWithManager(t.Context(), []string{"--daemon", "--server", "https://example.invalid", "--pair", "never-submit"}, io.Discard, io.Discard, manager); err == nil || !strings.Contains(err.Error(), "--local-only") {
		t.Fatalf("implicit tunnel enrollment not rejected: %v", err)
	}
	saved, err := manager.Config()
	if err != nil || !reflect.DeepEqual(cfg, saved) {
		t.Fatalf("validation changed saved config: %+v %v", saved, err)
	}
}
