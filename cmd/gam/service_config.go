package main

import (
	"errors"
	"flag"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/daemon"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/server"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

// serviceConfig is shared by serve, connect and the in-process daemon. The
// service manager retains only RuntimeOptions and the resolved paths.
type serviceConfig struct {
	daemon.RuntimeOptions
	workspace, stateDir string
	explicit            map[string]bool
	maxUploadBytes      int64
	allowBridge         bool
}

// Repeated values replace a saved list on first occurrence. Explicitly empty
// lists are validated by the command (only an install can clear a saved list).
func bindListFlag(flags *flag.FlagSet, name, usage string, dst *[]string) {
	first := true
	flags.Func(name, usage, func(value string) error {
		if strings.TrimSpace(value) == "" && (value != "" || flags.Name() == "serve") {
			return errors.New("empty list value")
		}
		if first {
			*dst = nil
			first = false
		}
		*dst = append(*dst, value)
		return nil
	})
}

// Preserve the command-specific defaults and help text for shared flags.
func (cfg *serviceConfig) bindFlags(flags *flag.FlagSet) {
	usage := func(serve, connect string) string {
		if flags.Name() == "serve" {
			return serve
		}
		return connect
	}
	flags.StringVar(&cfg.workspace, "workspace", usage("", "."), usage("explicitly trusted local workspace", "trusted local workspace"))
	flags.StringVar(&cfg.stateDir, "state-dir", "", usage("private local operation state outside workspace", "private state outside workspace (default: user config directory/gam)"))
	flags.StringVar(&cfg.ContainerRuntime, "container-runtime", "docker", usage("container backend: docker (default) or wslc (Windows WSL Containers)", "container backend: docker or wslc"))
	flags.StringVar(&cfg.DockerScope, "docker-scope", "", usage("enable container backend with an explicit persistent resource scope", "enable a persistent container backend with this scope"))
	flags.StringVar(&cfg.DockerHost, "docker-host", "", "operator-selected Docker Engine address")
	flags.StringVar(&cfg.WSLCSession, "wslc-session", "", usage("optional WSLC session name (--container-runtime=wslc)", "optional WSLC session name"))
	flags.Int64Var(&cfg.WSLCWorkspaceVHDBytes, "wslc-workspace-vhd-bytes", 0, usage("optional hard disk quota in bytes for WSLC VHD workspaces (0: guest driver)", "optional WSLC workspace VHD quota"))
	flags.BoolVar(&cfg.WSLCAllowUnboundedPids, "wslc-allow-unbounded-pids", false, usage("explicitly accept that WSLC root workloads have no enforced process limit", "accept WSLC root workloads without an enforced PID limit"))
	bindListFlag(flags, "image", usage("allowed preloaded container image (repeatable)", "allowed preloaded container image (repeatable or comma-separated)"), &cfg.AllowedImages)
	flags.StringVar(&cfg.BrowserExecutable, "browser-executable", "", "explicit local Chromium executable (fresh profile)")
	flags.BoolVar(&cfg.DisableBrowser, "disable-browser", false, "disable browser discovery and browser sessions")
	flags.BoolVar(&cfg.AllowHostDesktop, "allow-host-desktop", false, "allow preview and control of the interactive host desktop (Windows or macOS 14+)")
	bindPolicyFileFlag(flags, "desktop-policy-file", "desktop", "private desktop policy `file` outside the workspace (explicit negotiated grants)", &cfg.DesktopPolicyFile)
	flags.BoolVar(&cfg.AllowAndroid, "allow-android", false, "enable strict Android mobile backend (requires --mobile-policy-file)")
	flags.StringVar(&cfg.ADBExecutable, "adb-executable", "", "optional explicit adb executable path")
	flags.StringVar(&cfg.AndroidAgentJAR, "android-agent-jar", "", "optional explicit Android agent JAR path")
	flags.StringVar(&cfg.AndroidGuestDir, "android-guest-dir", "", "optional explicit Android guest binary directory")
	flags.StringVar(&cfg.EmulatorExecutable, "emulator-executable", "", "optional explicit Android emulator executable path")
	bindPolicyFileFlag(flags, "mobile-policy-file", "mobile", "private mobile policy `file` outside the workspace (required with --allow-android)", &cfg.MobilePolicyFile)
	flags.BoolVar(&cfg.AllowAndroidRoot, "allow-android-root", false, "enable live privilegeTier=root discovery and execution when granted by policy and the device is rooted")
	flags.BoolVar(&cfg.AllowAndroidDeviceOwner, "allow-android-device-owner", false, "explicitly allow mobile policy grants with privilegeTier=device_owner")
	flags.BoolVar(&cfg.AllowAndroidInsecureTCP, "allow-android-insecure-tcp", false, "explicitly allow unauthenticated ADB TCP devices (insecure; prefer USB or TLS mDNS)")
	flags.BoolVar(&cfg.AllowAndroidVirtualDisplay, "allow-android-virtual-display", false, "allow Android policy grants for shared managed virtual displays")
	flags.BoolVar(&cfg.AllowAndroidSandbox, "allow-android-sandbox", false, "allow Android policy grants for guest file, operation, and terminal sandbox access")
	bindListFlag(flags, "browser-origin", usage("allowed explicitly requested HTTP(S) navigation origin (repeatable)", "allowed HTTP(S) navigation origin (repeatable or comma-separated)"), &cfg.BrowserOrigins)
}

func bindPolicyFileFlag(flags *flag.FlagSet, name, label, usage string, dst *string) {
	var set bool
	flags.Func(name, usage, func(path string) error {
		if set || !utf8.ValidString(path) || strings.ContainsFunc(path, unicode.IsControl) {
			return fmt.Errorf("expected a single valid %s policy path", label)
		}
		set = true
		if path == "" { // An explicit empty override clears the saved daemon path.
			*dst = ""
			return nil
		}
		var err error
		*dst, err = absolutePath(path)
		return err
	})
}

func (cfg *serviceConfig) parse(flags *flag.FlagSet, args []string) error {
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	cfg.explicit = make(map[string]bool)
	flags.Visit(func(f *flag.Flag) {
		cfg.explicit[f.Name] = true
	})
	if flags.Name() == "serve" && cfg.DisableBrowser && (cfg.explicit["browser-executable"] || cfg.explicit["browser-origin"]) {
		return errBrowserFlags
	}
	if cfg.AndroidAgentJAR != "" {
		var err error
		if cfg.AndroidAgentJAR, err = absolutePath(cfg.AndroidAgentJAR); err != nil {
			return err
		}
	}
	if cfg.AndroidGuestDir != "" {
		var err error
		if cfg.AndroidGuestDir, err = absolutePath(cfg.AndroidGuestDir); err != nil {
			return err
		}
	}
	if flags.Name() == "serve" {
		return cfg.validateServePolicies()
	}
	return nil
}

var (
	errBrowserFlags      = errors.New("--disable-browser cannot be combined with --browser-executable or --browser-origin")
	errDesktopPolicyPath = errors.New("--desktop-policy-file requires a non-empty path")
	errMobilePolicyPath  = errors.New("--mobile-policy-file requires a non-empty path")
)

func (cfg serviceConfig) emptyDesktopPolicy() bool {
	return cfg.explicit["desktop-policy-file"] && cfg.DesktopPolicyFile == ""
}

func (cfg serviceConfig) emptyMobilePolicy() bool {
	return cfg.explicit["mobile-policy-file"] && cfg.MobilePolicyFile == ""
}

func (cfg serviceConfig) hasAndroidOptions() bool {
	return cfg.ADBExecutable != "" || cfg.AndroidAgentJAR != "" || cfg.AndroidGuestDir != "" || cfg.EmulatorExecutable != "" || cfg.MobilePolicyFile != "" || cfg.AllowAndroidRoot || cfg.AllowAndroidDeviceOwner || cfg.AllowAndroidInsecureTCP || cfg.AllowAndroidVirtualDisplay || cfg.AllowAndroidSandbox
}

func (cfg serviceConfig) validateAndroidFlags() error {
	if !cfg.AllowAndroid {
		if cfg.hasAndroidOptions() {
			return errors.New("android flags require --allow-android")
		}
		return nil
	}
	if cfg.MobilePolicyFile == "" {
		return errors.New("--allow-android requires --mobile-policy-file")
	}
	return nil
}

func (cfg serviceConfig) validateServePolicies() error {
	if cfg.emptyDesktopPolicy() {
		return errDesktopPolicyPath
	}
	if cfg.emptyMobilePolicy() {
		return errMobilePolicyPath
	}
	return cfg.validateAndroidFlags()
}

func (cfg serviceConfig) hasWSLCOptions() bool {
	return cfg.WSLCSession != "" || cfg.WSLCWorkspaceVHDBytes != 0 || cfg.WSLCAllowUnboundedPids
}

func (cfg serviceConfig) serverConfig() (server.Config, error) {
	config := server.Config{
		Workspace: cfg.workspace, StateDir: cfg.stateDir, MaxUploadBytes: cfg.maxUploadBytes,
		ContainerRuntime: cfg.ContainerRuntime, DockerScope: cfg.DockerScope, DockerHost: cfg.DockerHost,
		AllowedImages: cfg.AllowedImages, AllowBridge: cfg.allowBridge,
		DesktopPolicyFile:          cfg.DesktopPolicyFile,
		AllowAndroid:               cfg.AllowAndroid,
		ADBExecutable:              cfg.ADBExecutable,
		AndroidAgentJAR:            cfg.AndroidAgentJAR,
		AndroidGuestDir:            cfg.AndroidGuestDir,
		EmulatorExecutable:         cfg.EmulatorExecutable,
		MobilePolicyFile:           cfg.MobilePolicyFile,
		AllowAndroidRoot:           cfg.AllowAndroidRoot,
		AllowAndroidDeviceOwner:    cfg.AllowAndroidDeviceOwner,
		AllowAndroidInsecureTCP:    cfg.AllowAndroidInsecureTCP,
		AllowAndroidVirtualDisplay: cfg.AllowAndroidVirtualDisplay,
		AllowAndroidSandbox:        cfg.AllowAndroidSandbox,
		WSLCOptions:                machine.WSLCOptions{Session: cfg.WSLCSession, WorkspaceVHDBytes: cfg.WSLCWorkspaceVHDBytes, AllowUnboundedPids: cfg.WSLCAllowUnboundedPids},
		BrowserExecutable:          cfg.BrowserExecutable, BrowserOrigins: cfg.BrowserOrigins, AllowHostDesktop: cfg.AllowHostDesktop,
	}
	if err := configureBrowser(&config, cfg.DisableBrowser); err != nil {
		return server.Config{}, err
	}
	return config, nil
}

func configureBrowser(config *server.Config, disabled bool) error {
	if disabled {
		if config.BrowserExecutable != "" || len(config.BrowserOrigins) > 0 {
			return errBrowserFlags
		}
		return nil
	}
	if config.Workspace != "" && config.BrowserExecutable == "" {
		config.BrowserExecutable = machine.DiscoverBrowserExecutable()
	}
	if config.BrowserExecutable == "" && len(config.BrowserOrigins) > 0 {
		return errors.New("--browser-origin requires an installed browser; discovery found none (set --browser-executable)")
	}
	return nil
}

func serviceHTTPServer(handler http.Handler) *http.Server {
	return &http.Server{
		Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 60 * time.Second,
		IdleTimeout: 90 * time.Second, MaxHeaderBytes: 16 << 10,
	}
}
