package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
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
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/server"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/tunnel"
)

type connectOptions struct {
	serviceConfig
	serverURL, pair, credentialsFile, name string
	docker, wslc, daemon, localOnly        bool
}

const defaultLocalListen = "127.0.0.1:0"

func (opts *connectOptions) bindRuntimeFlags(flags *flag.FlagSet) {
	opts.bindFlags(flags)
	flags.StringVar(&opts.LocalListen, "local-listen", defaultLocalListen, "authenticated local management listener (literal loopback IP:port; 0 selects an ephemeral port)")
	flags.BoolVar(&opts.AllowInsecureHTTP, "allow-insecure-http", false, "allow an HTTP server for local testing")
}

func parseConnectOptions(args []string, stderr io.Writer) (connectOptions, error) {
	opts, err := parseConnectFlags(args, stderr, nil, nil)
	if err != nil {
		return opts, err
	}
	return finishConnectOptions(opts, !opts.daemon)
}

// Register the flags before applying the base: registered flag values point to
// the fields of opts. Parsing can then change only options the caller supplied.
func parseConnectFlags(args []string, stderr io.Writer, jsonOutput *bool, base *connectOptions) (connectOptions, error) {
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
	opts.bindRuntimeFlags(flags)
	flags.StringVar(&opts.name, "name", "", "optional pairing display name")
	flags.BoolVar(&opts.daemon, "daemon", false, "install and start a user background service")
	flags.BoolVar(&opts.docker, "docker", false, "enable the Docker container backend")
	flags.BoolVar(&opts.wslc, "wslc", false, "enable the Windows WSL Containers backend")
	if base != nil {
		opts = *base
	}
	if err := opts.parse(flags, args); err != nil {
		return opts, err
	}
	if base != nil {
		opts.explicit["workspace"] = true
	}
	return opts, nil
}

func finishConnectOptions(opts connectOptions, standalone bool) (connectOptions, error) {
	if standalone {
		if err := opts.validateServePolicies(); err != nil {
			return opts, err
		}
		if opts.DisableBrowser && (opts.explicit["browser-executable"] || opts.explicit["browser-origin"]) {
			return opts, errBrowserFlags
		}
	} else if err := opts.validateAndroidFlags(); err != nil {
		return opts, err
	}
	for _, values := range [][]string{opts.AllowedImages, opts.BrowserOrigins} {
		for _, value := range values {
			if value == "" && (standalone || len(values) != 1) {
				return opts, errors.New("an empty list override must be the only value in a daemon install")
			}
		}
	}
	opts.splitLists()
	if err := validateConnectOptions(&opts); err != nil {
		return opts, err
	}
	return opts, nil
}

func (opts *connectOptions) splitLists() {
	opts.AllowedImages = splitCommaValues(opts.AllowedImages)
	opts.BrowserOrigins = splitCommaValues(opts.BrowserOrigins)
}

func validateConnectOptions(opts *connectOptions) error {
	if opts.localOnly && (opts.pair != "" || opts.serverURL != "") {
		return errors.New("--local-only cannot be combined with --pair or --server")
	}
	if err := connectstate.ValidateLocalAddress(opts.LocalListen); err != nil {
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
	if opts.DisableBrowser && (opts.BrowserExecutable != "" || len(opts.BrowserOrigins) > 0) {
		return errBrowserFlags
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
	if opts.ContainerRuntime != "docker" && opts.ContainerRuntime != "wslc" {
		return errors.New("--container-runtime must be docker or wslc")
	}
	if opts.wslc {
		if opts.docker {
			return errors.New("--docker and --wslc cannot be used together")
		}
		opts.ContainerRuntime = "wslc"
	}
	if opts.wslc && !opts.WSLCAllowUnboundedPids {
		return errors.New("--wslc-allow-unbounded-pids is required with --wslc")
	}
	if opts.docker && opts.DockerScope == "" {
		return errors.New("--docker requires --docker-scope and at least one --image")
	}
	if err := validateWSLCConnectOptions(opts); err != nil {
		return err
	}
	if opts.DockerScope == "" && (opts.DockerHost != "" || len(opts.AllowedImages) > 0 || opts.ContainerRuntime == "wslc") {
		return errors.New("container flags require --docker-scope")
	}
	return nil
}

func validateWSLCConnectOptions(opts *connectOptions) error {
	if !opts.hasWSLCOptions() {
		return nil
	}
	if opts.ContainerRuntime != "wslc" {
		return errors.New("WSLC flags require --container-runtime=wslc")
	}
	if !opts.WSLCAllowUnboundedPids {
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
	opts, err := parseConnectFlags(args, stderr, nil, nil)
	if err != nil {
		return err
	}
	if opts.daemon {
		opts, err = prepareDaemonOptions(&manager, "install", opts, args)
	} else {
		opts, err = finishConnectOptions(opts, true)
	}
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

func connectServerConfig(opts connectOptions, worker, token string) (server.Config, error) {
	if token == "" {
		value := make([]byte, 32)
		if _, err := rand.Read(value); err != nil {
			return server.Config{}, err
		}
		token = hex.EncodeToString(value)
	}
	if opts.DockerScope == "" {
		opts.ContainerRuntime = ""
	}
	config, err := opts.serverConfig()
	if err != nil {
		return server.Config{}, err
	}
	config.Token, config.WorkerPath = token, worker
	return config, nil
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
		credentials, err := tunnel.PairWithCapabilities(ctx, opts.serverURL, opts.pair, opts.name, opts.AllowInsecureHTTP, tunnelCapabilities(backends, machines))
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
	statusConfig := opts.daemonConfig(worker, config.BrowserExecutable)
	if err := manager.Install(ctx, statusConfig); err != nil {
		return err
	}
	return writeDaemonInstalled(stdout, statusConfig, credentials)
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
	if opts.explicit["workspace"] {
		return opts, nil
	}
	inside, err := defaultWorkspaceContainsState(opts.workspace, opts.stateDir)
	if err != nil {
		return opts, fmt.Errorf("check default workspace: %w", err)
	}
	if !inside {
		return opts, nil
	}
	home, homeErr := os.UserHomeDir()
	if homeErr == nil && home != "" {
		fallback := filepath.Join(home, "gam-workspace")
		if mkErr := os.MkdirAll(fallback, 0o700); mkErr != nil {
			return opts, fmt.Errorf("create default workspace %s: %w", fallback, mkErr)
		}
		opts.workspace = fallback
	}
	return opts, nil
}

func defaultWorkspaceContainsState(workspace, stateDir string) (bool, error) {
	if inside, err := platform.PathInsideDir(workspace, stateDir); err != nil || inside {
		return inside, err
	}
	// The working directory and HOME can name the same directory through
	// different symlinks. Resolve them only for comparison, preserving user paths.
	workspace, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		return false, err
	}
	stateDir, _, err = platform.ResolveStateDir(stateDir)
	if err != nil {
		return false, err
	}
	return platform.PathInsideDir(workspace, stateDir)
}

func splitCommaValues(values []string) []string {
	var result []string
	for _, value := range values {
		for _, item := range strings.Split(value, ",") {
			if strings.TrimSpace(item) != "" {
				result = append(result, strings.TrimSpace(item))
			}
		}
	}
	return result
}

const connectUsage = "usage: gam connect [--daemon] [--local-only | --server URL --pair TOKEN] --workspace DIR [--state-dir DIR] [--local-listen 127.0.0.1:0] [--docker --docker-scope SCOPE --image IMAGE] [--wslc --docker-scope SCOPE --image IMAGE --wslc-allow-unbounded-pids] [--disable-browser | --browser-executable PATH] [--browser-origin ORIGIN] [--allow-host-desktop] [--desktop-policy-file FILE]"
