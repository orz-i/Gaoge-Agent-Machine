package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/daemon"
)

func TestHostDesktopOptInFlagsAndDaemonRoundTrip(t *testing.T) {
	worker, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{false, true} {
		args := []string{"--disable-browser"}
		if enabled {
			args = append(args, "--allow-host-desktop")
		}
		opts, err := parseConnectOptions(args, io.Discard)
		if err != nil || opts.AllowHostDesktop != enabled {
			t.Fatalf("connect flag %+v %v", opts, err)
		}
		config, err := connectServerConfig(opts, worker, strings.Repeat("t", 32))
		if err != nil || config.AllowHostDesktop != enabled {
			t.Fatalf("server config %+v %v", config, err)
		}
		service := opts.daemonConfig(worker, config.BrowserExecutable)
		if args := service.ConnectArgs(); slices.Contains(args, "--allow-host-desktop") != enabled {
			t.Fatalf("daemon args %v", args)
		}
		saved, err := optionsFromDaemonConfig(service)
		if err != nil || saved.AllowHostDesktop != enabled {
			t.Fatalf("roundtrip %+v %v", saved, err)
		}
		serve, err := parseServeOptions(args, io.Discard)
		if err != nil || serve.config.AllowHostDesktop != enabled {
			t.Fatalf("serve flag %+v %v", serve, err)
		}
	}
	capabilities := tunnelCapabilities([]string{"local"}, []v1.Machine{{ID: "local", Desktop: true}})
	if len(capabilities.Machines) != 1 || !capabilities.Machines[0].Desktop {
		t.Fatal("pairing lost desktop capability")
	}
}

func TestHostDesktopDaemonInstallAndConnectPersistOptIn(t *testing.T) {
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
	args := []string{"--local-only", "--workspace", workspace, "--state-dir", state, "--disable-browser", "--allow-host-desktop"}
	if err := runDaemonWithManager(context.Background(), append([]string{"install"}, args...), io.Discard, io.Discard, manager); err != nil {
		t.Fatal(err)
	}
	saved, err := manager.Config()
	if err != nil || saved.Runtime == nil || !saved.Runtime.AllowHostDesktop || len(saved.ExtraArgs) != 0 {
		t.Fatalf("install config %+v %v", saved, err)
	}
	requested, err := parseConnectOptions(nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err := loadSavedDaemonOptions(manager, "status", requested)
	if err != nil || !reloaded.AllowHostDesktop {
		t.Fatalf("reload %+v %v", reloaded, err)
	}
	requested, err = parseConnectOptions([]string{"--allow-host-desktop=false"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	reloaded, err = loadSavedDaemonOptions(manager, "install", requested)
	if err != nil || reloaded.AllowHostDesktop {
		t.Fatalf("explicit disable %+v %v", reloaded, err)
	}
	if err := runConnectWithManager(context.Background(), append(args, "--daemon"), io.Discard, io.Discard, manager); err != nil {
		t.Fatal(err)
	}
	saved, err = manager.Config()
	if err != nil || saved.Runtime == nil || !saved.Runtime.AllowHostDesktop || len(saved.ExtraArgs) != 0 {
		t.Fatalf("connect daemon config %+v %v", saved, err)
	}
}
