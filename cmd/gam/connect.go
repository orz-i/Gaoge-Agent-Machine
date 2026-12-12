package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/connectstate"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/daemon"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/server"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/tunnel"
)

type connectOptions struct {
	serverURL, pair, credentialsFile, workspace, stateDir, name  string
	localListen                                                  string
	dockerScope, dockerHost, containerRuntime, browserExecutable string
	images, browserOrigins                                       imageFlags
	wslcSession                                                  string
	wslcWorkspaceVHDBytes                                        int64
	docker, wslc, daemon, allowInsecure, wslcAllowUnboundedPids  bool
	localOnly, workspaceExplicit                                 bool
	disableBrowser                                               bool
	allowHostDesktop                                             bool
}

func parseConnectOptions(args []string, stderr io.Writer) (connectOptions, error) {
	return parseConnectFlags(args, stderr, nil)
}

func parseConnectFlags(args []string, stderr io.Writer, jsonOutput *bool) (connectOptions, error) {
	var opts connectOptions
	flags := flag.NewFlagSet("connect", flag.ContinueOnError)
	flags.SetOutput(stderr)
	if jsonOutput != nil {
		flags.BoolVar(jsonOutput, "json", false, "report service manager and authenticated runtime status as JSON")
	}
	flags.BoolVar(&opts.localOnly, "local-only", false, "run local management without pairing, tunnel credentials or an outbound tunnel")
	flags.StringVar(&opts.serverURL, "server", "", "Gaoge server HTTPS origin (defaults to saved credentials)")
	flags.StringVar(&opts.pair, "pair", "", "one-time pairing token")
	flags.StringVar(&opts.credentialsFile, "credentials-file", "", "private credentials file (default: <state-dir>/tunnel-credentials.json)")
	flags.StringVar(&opts.workspace, "workspace", ".", "trusted local workspace")
	flags.StringVar(&opts.stateDir, "state-dir", "", "private state outside workspace (default: user config directory/gam)")
	flags.StringVar(&opts.localListen, "local-listen", "127.0.0.1:0", "authenticated local management listener (literal loopback IP:port; 0 selects an ephemeral port)")
	flags.StringVar(&opts.name, "name", "", "optional pairing display name")
	flags.BoolVar(&opts.allowInsecure, "allow-insecure-http", false, "allow an HTTP server for local testing")
	flags.BoolVar(&opts.daemon, "daemon", false, "install and start a user background service")
	flags.BoolVar(&opts.docker, "docker", false, "enable the Docker container backend")
	flags.BoolVar(&opts.wslc, "wslc", false, "enable the Windows WSL Containers backend")
	flags.StringVar(&opts.dockerScope, "docker-scope", "", "enable a persistent container backend with this scope")
	flags.StringVar(&opts.dockerHost, "docker-host", "", "operator-selected Docker Engine address")
	flags.StringVar(&opts.containerRuntime, "container-runtime", "docker", "container backend: docker or wslc")
	flags.Var(&opts.images, "image", "allowed preloaded container image (repeatable or comma-separated)")
	flags.StringVar(&opts.wslcSession, "wslc-session", "", "optional WSLC session name")
	flags.Int64Var(&opts.wslcWorkspaceVHDBytes, "wslc-workspace-vhd-bytes", 0, "optional WSLC workspace VHD quota")
	flags.BoolVar(&opts.wslcAllowUnboundedPids, "wslc-allow-unbounded-pids", false, "accept WSLC root workloads without an enforced PID limit")
	flags.StringVar(&opts.browserExecutable, "browser-executable", "", "explicit local Chromium executable (fresh profile)")
	flags.BoolVar(&opts.disableBrowser, "disable-browser", false, "disable browser discovery and browser sessions")
	flags.BoolVar(&opts.allowHostDesktop, "allow-host-desktop", false, "allow preview and control of the interactive Windows host desktop")
	flags.Var(&opts.browserOrigins, "browser-origin", "allowed HTTP(S) navigation origin (repeatable or comma-separated)")
	if err := flags.Parse(args); err != nil {
		return opts, err
	}
	if flags.NArg() != 0 {
		return opts, errors.New("unexpected positional arguments")
	}
	var explicitBrowserFlag bool
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "workspace" {
			opts.workspaceExplicit = true
		}
		if f.Name == "browser-executable" || f.Name == "browser-origin" {
			explicitBrowserFlag = true
		}
	})
	if opts.disableBrowser && explicitBrowserFlag {
		return opts, errors.New("--disable-browser cannot be combined with --browser-executable or --browser-origin")
	}
	if err := validateConnectOptions(&opts); err != nil {
		return opts, err
	}
	opts.images = splitCommaValues(opts.images)
	opts.browserOrigins = splitCommaValues(opts.browserOrigins)
	return opts, nil
}

func validateConnectOptions(opts *connectOptions) error {
	if opts.localOnly && (opts.pair != "" || opts.serverURL != "") {
		return errors.New("--local-only cannot be combined with --pair or --server")
	}
	if err := connectstate.ValidateLocalAddress(opts.localListen); err != nil {
		return fmt.Errorf("--local-listen %w", err)
	}
	if opts.pair != "" && opts.serverURL == "" {
		return errors.New("--server is required with --pair")
	}
	if err := fillConnectDefaults(opts); err != nil {
		return err
	}
	if err := validateContainerConnectOptions(opts); err != nil {
		return err
	}
	if opts.disableBrowser && (opts.browserExecutable != "" || len(opts.browserOrigins) > 0) {
		return errors.New("--disable-browser cannot be combined with --browser-executable or --browser-origin")
	}
	return nil
}

func fillConnectDefaults(opts *connectOptions) error {
	if opts.stateDir == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return err
		}
		opts.stateDir = filepath.Join(dir, "gam")
	}
	if opts.credentialsFile == "" {
		opts.credentialsFile = filepath.Join(opts.stateDir, "tunnel-credentials.json")
	}
	return nil
}

func validateContainerConnectOptions(opts *connectOptions) error {
	if opts.containerRuntime != "docker" && opts.containerRuntime != "wslc" {
		return errors.New("--container-runtime must be docker or wslc")
	}
	if opts.wslc {
		if opts.docker {
			return errors.New("--docker and --wslc cannot be used together")
		}
		opts.containerRuntime = "wslc"
	}
	if opts.wslc && !opts.wslcAllowUnboundedPids {
		return errors.New("--wslc-allow-unbounded-pids is required with --wslc")
	}
	if opts.docker && opts.dockerScope == "" {
		return errors.New("--docker requires --docker-scope and at least one --image")
	}
	if err := validateWSLCConnectOptions(opts); err != nil {
		return err
	}
	if opts.dockerScope == "" && (opts.dockerHost != "" || len(opts.images) > 0 || opts.containerRuntime == "wslc") {
		return errors.New("container flags require --docker-scope")
	}
	return nil
}

func validateWSLCConnectOptions(opts *connectOptions) error {
	if opts.wslcSession == "" && opts.wslcWorkspaceVHDBytes == 0 && !opts.wslcAllowUnboundedPids {
		return nil
	}
	if opts.containerRuntime != "wslc" {
		return errors.New("WSLC flags require --container-runtime=wslc")
	}
	if !opts.wslcAllowUnboundedPids {
		return errors.New("--wslc-allow-unbounded-pids is required with --container-runtime=wslc")
	}
	return nil
}

func runConnect(ctx context.Context, args []string, stdout, stderr io.Writer) (err error) {
	return runConnectWithManager(ctx, args, stdout, stderr, nil)
}

func runConnectWithManager(ctx context.Context, args []string, stdout, stderr io.Writer, manager *daemon.Manager) (err error) {
	if len(args) == 1 && (args[0] == "help" || args[0] == "--help") {
		_, err := fmt.Fprintln(stdout, connectUsage)
		return err
	}
	opts, err := parseConnectOptions(args, stderr)
	if err != nil {
		return err
	}
	opts, err = resolveConnectPathOptions(opts)
	if err != nil {
		return err
	}
	return runConnectOptions(ctx, opts, stdout, stderr, manager)
}

func runConnectOptions(ctx context.Context, opts connectOptions, stdout, stderr io.Writer, manager *daemon.Manager) (err error) {
	token, err := connectstate.TokenForStart(opts.stateDir)
	if err != nil {
		return fmt.Errorf("load local management credential: %w", err)
	}
	worker, err := connectWorkerPath()
	if err != nil {
		return err
	}
	// Validate the workspace and private operation state before consuming the
	// one-time pairing token or publishing credentials.
	config, err := connectServerConfig(opts, worker, token)
	if err != nil {
		return err
	}
	localRuntime := connectstate.New(opts.stateDir)
	config.ConnectStatus = localRuntime.Snapshot
	service, err := server.New(config)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, service.Close()) }()
	if !opts.daemon {
		if err := localRuntime.Start(token); err != nil {
			return err
		}
		defer func() { err = errors.Join(err, localRuntime.Close()) }()
	} else if err := connectstate.PersistToken(opts.stateDir, token); err != nil {
		return fmt.Errorf("save local management credential: %w", err)
	}
	credentials, err := resolveConnectCredentials(ctx, opts, service)
	if err != nil {
		return err
	}
	if opts.daemon {
		if err := service.Close(); err != nil {
			return err
		}
		return installConnectDaemon(ctx, stdout, worker, opts, credentials, config, manager)
	}
	return runConnectListeners(ctx, opts, service, localRuntime, credentials, token, stdout, stderr)
}

func connectWorkerPath() (string, error) {
	worker, err := os.Executable()
	if err != nil {
		return "", err
	}
	return absolutePath(worker)
}

func resolveConnectCredentials(ctx context.Context, opts connectOptions, service *server.Server) (tunnel.Credentials, error) {
	if opts.localOnly {
		return tunnel.Credentials{}, nil
	}
	if opts.pair != "" {
		backends, machines, capabilityErr := service.Capabilities(ctx)
		if capabilityErr != nil {
			return tunnel.Credentials{}, capabilityErr
		}
		credentials, err := tunnel.PairWithCapabilities(ctx, opts.serverURL, opts.pair, opts.name, opts.allowInsecure, tunnelCapabilities(backends, machines))
		if err != nil {
			return tunnel.Credentials{}, err
		}
		if err := tunnel.SaveCredentials(opts.credentialsFile, credentials); err != nil {
			return tunnel.Credentials{}, fmt.Errorf("save tunnel credentials: %w", err)
		}
		return credentials, nil
	}
	credentials, err := tunnel.LoadCredentials(opts.credentialsFile)
	if err != nil {
		return tunnel.Credentials{}, fmt.Errorf("load tunnel credentials (use --pair for initial enrollment): %w", err)
	}
	if opts.serverURL != "" && opts.serverURL != credentials.ServerURL && opts.serverURL != credentials.ServerURL+"/" {
		return tunnel.Credentials{}, errors.New("--server differs from saved credentials; pair with the new server explicitly")
	}
	return credentials, nil
}

func tunnelCapabilities(backends []string, machines []v1.Machine) tunnel.Capabilities {
	result := tunnel.Capabilities{
		Backends: backends,
		OS:       runtime.GOOS, Arch: runtime.GOARCH, DefaultShell: server.DefaultShellForBackend("local"),
	}
	for _, machine := range machines {
		result.Machines = append(result.Machines, tunnel.PairingMachine{
			ID: machine.ID, Backend: machine.Backend, State: string(machine.State),
			Terminal: machine.Terminal, Browser: machine.Browser, Desktop: machine.Desktop,
			OS: machine.OS, Arch: machine.Arch, DefaultShell: machine.DefaultShell,
		})
	}
	return result
}

func installConnectDaemon(ctx context.Context, stdout io.Writer, worker string, opts connectOptions, credentials tunnel.Credentials, config server.Config, manager *daemon.Manager) error {
	paths, err := absoluteDaemonPaths(worker, opts)
	if err != nil {
		return err
	}
	if manager == nil {
		manager, err = daemon.NewManager(daemon.ManagerOptions{})
		if err != nil {
			return err
		}
	}
	statusConfig := daemon.Config{Executable: paths.executable, CredentialsFile: paths.credentials, Workspace: paths.workspace, StateDir: paths.state, LocalOnly: opts.localOnly, ExtraArgs: connectDaemonArgs(opts, config)}
	if err := manager.Install(ctx, statusConfig); err != nil {
		return err
	}
	return writeDaemonInstalled(stdout, statusConfig, credentials)
}

type absoluteDaemonConfig struct {
	executable, credentials, workspace, state string
}

func absoluteDaemonPaths(worker string, opts connectOptions) (absoluteDaemonConfig, error) {
	executable, err := absolutePath(worker)
	if err != nil {
		return absoluteDaemonConfig{}, err
	}
	credentials, err := absolutePath(opts.credentialsFile)
	if err != nil {
		return absoluteDaemonConfig{}, err
	}
	workspace, err := absolutePath(opts.workspace)
	if err != nil {
		return absoluteDaemonConfig{}, err
	}
	state, err := absolutePath(opts.stateDir)
	if err != nil {
		return absoluteDaemonConfig{}, err
	}
	return absoluteDaemonConfig{executable, credentials, workspace, state}, nil
}

func resolveConnectPathOptions(opts connectOptions) (connectOptions, error) {
	var err error
	if opts.credentialsFile, err = absolutePath(opts.credentialsFile); err != nil {
		return opts, fmt.Errorf("resolve credentials file: %w", err)
	}
	if opts.workspace, err = absolutePath(opts.workspace); err != nil {
		return opts, fmt.Errorf("resolve workspace: %w", err)
	}
	if opts.stateDir, err = absolutePath(opts.stateDir); err != nil {
		return opts, fmt.Errorf("resolve state directory: %w", err)
	}
	if !opts.workspaceExplicit && pathContainsPath(opts.workspace, opts.stateDir) {
		home, homeErr := os.UserHomeDir()
		if homeErr == nil && home != "" {
			fallback := filepath.Join(home, "gam-workspace")
			if mkErr := os.MkdirAll(fallback, 0o700); mkErr != nil {
				return opts, fmt.Errorf("create default workspace %s: %w", fallback, mkErr)
			}
			opts.workspace = fallback
		}
	}
	return opts, nil
}

func pathContainsPath(base, target string) bool {
	if !strings.EqualFold(filepath.VolumeName(base), filepath.VolumeName(target)) {
		return false
	}
	rel, err := filepath.Rel(base, target)
	return err == nil && filepath.IsLocal(rel)
}

func splitCommaValues(values imageFlags) imageFlags {
	var result imageFlags
	for _, value := range values {
		for _, item := range strings.Split(value, ",") {
			if strings.TrimSpace(item) != "" {
				result = append(result, strings.TrimSpace(item))
			}
		}
	}
	return result
}

const connectUsage = "usage: gam connect [--daemon] [--local-only | --server URL --pair TOKEN] --workspace DIR [--state-dir DIR] [--local-listen 127.0.0.1:0] [--docker --docker-scope SCOPE --image IMAGE] [--wslc --docker-scope SCOPE --image IMAGE --wslc-allow-unbounded-pids] [--disable-browser | --browser-executable PATH] [--browser-origin ORIGIN] [--allow-host-desktop]"
