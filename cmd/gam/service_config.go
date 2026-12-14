package main

import (
	"errors"
	"flag"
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

type imageFlags []string

func (f *imageFlags) String() string { return strings.Join(*f, ",") }
func (f *imageFlags) Set(s string) error {
	if strings.TrimSpace(s) == "" {
		return errors.New("empty image")
	}
	*f = append(*f, s)
	return nil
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
	flags.Var((*imageFlags)(&cfg.AllowedImages), "image", usage("allowed preloaded container image (repeatable)", "allowed preloaded container image (repeatable or comma-separated)"))
	flags.StringVar(&cfg.BrowserExecutable, "browser-executable", "", "explicit local Chromium executable (fresh profile)")
	flags.BoolVar(&cfg.DisableBrowser, "disable-browser", false, "disable browser discovery and browser sessions")
	flags.BoolVar(&cfg.AllowHostDesktop, "allow-host-desktop", false, "allow preview and control of the interactive host desktop (Windows or macOS 14+)")
	var policySet bool
	flags.Func("desktop-policy-file", "private desktop policy `file` outside the workspace (explicit grants including legacy)", func(path string) error {
		if policySet || !utf8.ValidString(path) || strings.ContainsFunc(path, unicode.IsControl) {
			return errors.New("expected a single valid desktop policy path")
		}
		policySet = true
		if path == "" { // An explicit empty override can clear a saved daemon path.
			return nil
		}
		var err error
		cfg.DesktopPolicyFile, err = absolutePath(path)
		return err
	})
	flags.Var((*imageFlags)(&cfg.BrowserOrigins), "browser-origin", usage("allowed explicitly requested HTTP(S) navigation origin (repeatable)", "allowed HTTP(S) navigation origin (repeatable or comma-separated)"))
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
	if cfg.DisableBrowser && (cfg.explicit["browser-executable"] || cfg.explicit["browser-origin"]) {
		return errBrowserFlags
	}
	if flags.Name() == "serve" && cfg.emptyDesktopPolicy() {
		return errDesktopPolicyPath
	}
	return nil
}

var errBrowserFlags = errors.New("--disable-browser cannot be combined with --browser-executable or --browser-origin")

var errDesktopPolicyPath = errors.New("--desktop-policy-file requires a non-empty path")

func (cfg serviceConfig) emptyDesktopPolicy() bool {
	return cfg.explicit["desktop-policy-file"] && cfg.DesktopPolicyFile == ""
}

func (cfg serviceConfig) hasWSLCOptions() bool {
	return cfg.WSLCSession != "" || cfg.WSLCWorkspaceVHDBytes != 0 || cfg.WSLCAllowUnboundedPids
}

func (cfg serviceConfig) serverConfig() (server.Config, error) {
	config := server.Config{
		Workspace: cfg.workspace, StateDir: cfg.stateDir, MaxUploadBytes: cfg.maxUploadBytes,
		ContainerRuntime: cfg.ContainerRuntime, DockerScope: cfg.DockerScope, DockerHost: cfg.DockerHost,
		AllowedImages: cfg.AllowedImages, AllowBridge: cfg.allowBridge,
		DesktopPolicyFile: cfg.DesktopPolicyFile,
		WSLCOptions:       machine.WSLCOptions{Session: cfg.WSLCSession, WorkspaceVHDBytes: cfg.WSLCWorkspaceVHDBytes, AllowUnboundedPids: cfg.WSLCAllowUnboundedPids},
		BrowserExecutable: cfg.BrowserExecutable, BrowserOrigins: cfg.BrowserOrigins, AllowHostDesktop: cfg.AllowHostDesktop,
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
