package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/connectstate"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/daemon"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/server"
)

func TestDesktopPolicyPathFlags(t *testing.T) {
	t.Chdir(t.TempDir())
	path := filepath.Join("private", "operator policy.json")
	want, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"--disable-browser", "--desktop-policy-file", path}
	serve, err := parseServeOptions(args, io.Discard)
	if err != nil || serve.config.DesktopPolicyFile != want || serve.config.AllowHostDesktop {
		t.Fatalf("serve path %q: %v", serve.config.DesktopPolicyFile, err)
	}
	opts, err := parseConnectOptions(args, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := connectServerConfig(opts, "worker", strings.Repeat("t", 32))
	if err != nil || cfg.DesktopPolicyFile != want || cfg.AllowHostDesktop {
		t.Fatalf("connect path %q: %v", cfg.DesktopPolicyFile, err)
	}
	for _, invalid := range [][]string{
		{"--desktop-policy-file"},
		{"--desktop-policy-file="},
		{"--desktop-policy-file", "   "},
		{"--desktop-policy-file", "\nbad"},
		{"--desktop-policy-file", path, "--desktop-policy-file="},
	} {
		if _, err := parseServeOptions(invalid, io.Discard); err == nil {
			t.Errorf("invalid serve arguments accepted: %q", invalid)
		}
		if _, err := parseConnectOptions(invalid, io.Discard); err == nil {
			t.Errorf("invalid connect arguments accepted: %q", invalid)
		}
	}
}

func TestDesktopPolicyRejectedBeforeServiceStart(t *testing.T) {
	root := t.TempDir()
	workspace := t.TempDir()
	state := filepath.Join(root, "private-state")
	path := filepath.Join(root, "private", "policy.json")
	if err := platform.WritePrivateFile(path, []byte(`{"version":1,"version":1}`)); err != nil {
		t.Fatal(err)
	}
	args := []string{"--workspace", workspace, "--state-dir", state, "--disable-browser", "--desktop-policy-file", path}
	serve, err := parseServeOptions(args, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	serve.config.Token, serve.config.WorkerPath = strings.Repeat("k", 32), "worker"
	if s, err := server.New(serve.config); err == nil {
		closeTestResource(t, s)
		t.Fatal("serve accepted duplicate grant fields")
	} else if !strings.Contains(err.Error(), "desktop policy") {
		t.Fatal(err)
	}
	if err := platform.WritePrivateFile(path, []byte(`{"version":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := runConnect(t.Context(), append(args, "--local-only", "--desktop-policy-file="), io.Discard, io.Discard); err == nil {
		t.Fatal("duplicate policy flag bypassed configured policy")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	// Even if a missing policy accidentally permits startup the test cannot
	// run a listener indefinitely.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := runConnect(ctx, append(args, "--local-only"), io.Discard, io.Discard); !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "desktop policy") {
		t.Fatalf("connect accepted deleted policy: %v", err)
	}
	if _, err := os.Stat(filepath.Join(state, connectstate.TokenFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("published a credential before validating the policy: %v", err)
	}
	inside := filepath.Join(workspace, "private", "policy.json")
	if err := platform.WritePrivateFile(inside, []byte(`{"version":1}`)); err != nil {
		t.Fatal(err)
	}
	serve.config.DesktopPolicyFile = inside
	if s, err := server.New(serve.config); err == nil {
		closeTestResource(t, s)
		t.Fatal("workspace policy accepted")
	} else if !strings.Contains(err.Error(), "outside the workspace") {
		t.Fatal(err)
	}
}

func TestDesktopPolicyDaemonPersistenceAndExplicitRemoval(t *testing.T) {
	root := t.TempDir()
	manager, err := daemon.NewManager(daemon.ManagerOptions{
		GOOS: "linux", HomeDir: root, UserConfigDir: root, ConfigHome: root, Runner: daemonTestRunner{},
	})
	if err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(root, "private", "operator policy.json")
	second := filepath.Join(root, "private", "replacement.json")
	for _, path := range []string{first, second} {
		if err := platform.WritePrivateFile(path, []byte(`{"version":1,"interactive":["read_only"]}`)); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"--local-only", "--disable-browser", "--workspace", t.TempDir(), "--state-dir", filepath.Join(root, "state"), "--allow-host-desktop"}
	check := func(want string) {
		t.Helper()
		saved, err := manager.Config()
		if err != nil || saved.Runtime == nil || saved.Runtime.DesktopPolicyFile != want || !saved.Runtime.AllowHostDesktop || !saved.LocalOnly {
			t.Fatalf("persisted config %+v: %v", saved, err)
		}
		if argv := saved.ConnectArgs(); slices.Contains(argv, "--desktop-policy-file") != (want != "") || want != "" && !slices.Contains(argv, want) {
			t.Fatalf("lost path in service args: %q", argv)
		}
		reloaded, err := optionsFromDaemonConfig(saved)
		if err != nil || reloaded.DesktopPolicyFile != want {
			t.Fatalf("reloaded path %q: %v", reloaded.DesktopPolicyFile, err)
		}
	}
	run := func(args ...string) error {
		return runDaemonWithManager(t.Context(), args, io.Discard, io.Discard, manager)
	}
	if err := runConnectWithManager(t.Context(), append(args, "--daemon", "--desktop-policy-file", first), io.Discard, io.Discard, manager); err != nil {
		t.Fatal(err)
	}
	check(first)
	if err := run("install", "--local-listen", "127.0.0.1:0"); err != nil {
		t.Fatal(err)
	}
	check(first)
	if err := run("install", "--desktop-policy-file", second); err != nil {
		t.Fatal(err)
	}
	check(second)
	if err := run(append([]string{"install"}, args...)...); err != nil {
		t.Fatal(err)
	}
	check(second)
	if err := os.Remove(second); err != nil {
		t.Fatal(err)
	}
	if err := runConnectWithManager(t.Context(), append(args, "--daemon"), io.Discard, io.Discard, manager); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("re-install lost deleted policy: %v", err)
	}
	if err := run("install"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("install ignored deleted policy: %v", err)
	}
	check(second)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := runDaemonService(ctx, []string{"--config", filepath.Join(root, "gam", "daemon.json")}, io.Discard, io.Discard); !errors.Is(err, os.ErrNotExist) || !strings.Contains(err.Error(), "desktop policy") {
		t.Fatalf("in-process daemon ignored deleted policy: %v", err)
	}
	if err := run("stop"); err != nil {
		t.Fatalf("cannot stop after deletion: %v", err)
	}
	if err := run("install", "--desktop-policy-file=", "--allow-host-desktop"); err != nil {
		t.Fatal(err)
	}
	check("")
}
