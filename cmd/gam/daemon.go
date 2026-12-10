package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/connectstate"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/daemon"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/server"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/tunnel"
)

func runDaemon(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "help" {
		_, err := fmt.Fprintln(stdout, "usage: gam daemon <install|uninstall|status> [--credentials-file FILE] [--workspace DIR] [--state-dir DIR] [--local-listen LOOPBACK:PORT]")
		return err
	}
	action := args[0]
	if action != "install" && action != "uninstall" && action != "status" {
		return fmt.Errorf("unknown daemon action %q", action)
	}
	manager, opts, err := loadDaemonRuntimeOptions(args[1:], stderr)
	if err != nil {
		return err
	}
	switch action {
	case "install":
		return runDaemonInstall(ctx, stdout, opts, manager)
	case "uninstall":
		if err := manager.Uninstall(ctx); err != nil {
			return err
		}
		_, err := fmt.Fprintln(stdout, "GAM background service uninstalled; credentials were kept")
		return err
	default:
		return runDaemonStatus(ctx, stdout, opts, manager)
	}
}

func loadDaemonRuntimeOptions(args []string, stderr io.Writer) (*daemon.Manager, connectOptions, error) {
	opts, err := parseConnectOptions(args, stderr)
	if err != nil {
		return nil, opts, err
	}
	if opts.pair != "" || opts.serverURL != "" || opts.name != "" {
		return nil, opts, errors.New("daemon commands do not pair; use gam connect --pair first")
	}
	manager, err := daemon.NewManager(daemon.ManagerOptions{})
	if err != nil {
		return nil, opts, err
	}
	if !hasDaemonPathFlag(args) {
		if saved, loadErr := manager.Config(); loadErr == nil {
			localListen := opts.localListen
			opts, err = optionsFromDaemonConfig(saved)
			if err != nil {
				return nil, opts, err
			}
			for _, arg := range args {
				if arg == "--local-listen" || strings.HasPrefix(arg, "--local-listen=") {
					opts.localListen = localListen
					break
				}
			}
		} else if !errors.Is(loadErr, os.ErrNotExist) {
			return nil, opts, loadErr
		}
	}
	opts, err = resolveConnectPathOptions(opts)
	return manager, opts, err
}

func runDaemonInstall(ctx context.Context, stdout io.Writer, opts connectOptions, manager *daemon.Manager) error {
	paths, err := absoluteDaemonPathsFromExecutable(opts)
	if err != nil {
		return err
	}
	opts.credentialsFile, opts.workspace, opts.stateDir = paths.credentials, paths.workspace, paths.state
	credentials, err := tunnel.LoadCredentials(opts.credentialsFile)
	if err != nil {
		return fmt.Errorf("load tunnel credentials: %w", err)
	}
	worker := paths.executable
	localToken, err := connectstate.TokenForStart(opts.stateDir)
	if err != nil {
		return fmt.Errorf("load local management credential: %w", err)
	}
	config, err := connectServerConfig(opts, worker, localToken)
	if err != nil {
		return err
	}
	service, err := server.New(config)
	if err != nil {
		return err
	}
	if err := service.Close(); err != nil {
		return err
	}
	if err := connectstate.PersistToken(opts.stateDir, localToken); err != nil {
		return fmt.Errorf("save local management credential: %w", err)
	}
	configArgs := connectDaemonArgs(opts, config)
	serviceConfig := daemon.Config{Executable: worker, CredentialsFile: opts.credentialsFile, Workspace: opts.workspace, StateDir: opts.stateDir, ExtraArgs: configArgs}
	if err := manager.Install(ctx, serviceConfig); err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "GAM background service installed and started\nnode ID: %s\nserver URL: %s\nworkspace: %s\nlog: %s\n", credentials.NodePublicID, credentials.ServerURL, opts.workspace, serviceConfig.LogPath())
	return err
}

func absoluteDaemonPathsFromExecutable(opts connectOptions) (absoluteDaemonConfig, error) {
	rawWorker, err := os.Executable()
	if err != nil {
		return absoluteDaemonConfig{}, err
	}
	return absoluteDaemonPaths(rawWorker, opts)
}

func runDaemonStatus(ctx context.Context, stdout io.Writer, opts connectOptions, manager *daemon.Manager) error {
	status, err := manager.Inspect(ctx)
	if err != nil {
		return err
	}
	state := "installed but not running"
	if !status.Installed {
		state = "not installed"
	} else if status.Running {
		state = "installed and running"
	}
	if _, err := fmt.Fprintf(stdout, "GAM background service: %s\n", state); err != nil {
		return err
	}
	if err := writeConnectRuntimeStatus(ctx, stdout, opts.stateDir); err != nil {
		return err
	}
	credentials, err := tunnel.LoadCredentials(opts.credentialsFile)
	if errors.Is(err, os.ErrNotExist) {
		_, writeErr := fmt.Fprintln(stdout, "credentials: not found")
		return writeErr
	}
	if err != nil {
		return fmt.Errorf("load tunnel credentials: %w", err)
	}
	_, err = fmt.Fprintf(stdout, "node ID: %s\nserver URL: %s\n", credentials.NodePublicID, credentials.ServerURL)
	return err
}

func connectServerConfig(opts connectOptions, worker, token string) (server.Config, error) {
	if token == "" {
		value := make([]byte, 32)
		if _, err := rand.Read(value); err != nil {
			return server.Config{}, err
		}
		token = hex.EncodeToString(value)
	}
	config := server.Config{Token: token, Workspace: opts.workspace, StateDir: opts.stateDir, WorkerPath: worker, DockerScope: opts.dockerScope, DockerHost: opts.dockerHost, ContainerRuntime: opts.containerRuntime, AllowedImages: opts.images, BrowserExecutable: opts.browserExecutable, BrowserOrigins: opts.browserOrigins}
	if opts.dockerScope == "" {
		config.ContainerRuntime = ""
	}
	config.WSLCOptions.Session = opts.wslcSession
	config.WSLCOptions.WorkspaceVHDBytes = opts.wslcWorkspaceVHDBytes
	config.WSLCOptions.AllowUnboundedPids = opts.wslcAllowUnboundedPids
	return config, nil
}

func connectDaemonArgs(opts connectOptions, config server.Config) []string {
	args := []string{"--local-listen", opts.localListen}
	if opts.allowInsecure {
		args = append(args, "--allow-insecure-http")
	}
	if config.DockerScope != "" {
		args = append(args, "--docker-scope", config.DockerScope, "--container-runtime", config.ContainerRuntime)
		if config.DockerHost != "" {
			args = append(args, "--docker-host", config.DockerHost)
		}
		for _, image := range config.AllowedImages {
			args = append(args, "--image", image)
		}
	}
	if config.BrowserExecutable != "" {
		args = append(args, "--browser-executable", config.BrowserExecutable)
		for _, origin := range config.BrowserOrigins {
			args = append(args, "--browser-origin", origin)
		}
	}
	if config.WSLCOptions.Session != "" {
		args = append(args, "--wslc-session", config.WSLCOptions.Session)
	}
	if config.WSLCOptions.WorkspaceVHDBytes != 0 {
		args = append(args, "--wslc-workspace-vhd-bytes", fmt.Sprint(config.WSLCOptions.WorkspaceVHDBytes))
	}
	if config.WSLCOptions.AllowUnboundedPids {
		args = append(args, "--wslc-allow-unbounded-pids")
	}
	return args
}

func writeConnectRuntimeStatus(ctx context.Context, stdout io.Writer, stateDir string) error {
	saved, err := connectstate.LoadRuntime(stateDir)
	if errors.Is(err, os.ErrNotExist) {
		_, err = fmt.Fprintln(stdout, "connect runtime: unavailable\ntunnel: unknown")
		return err
	}
	if err != nil {
		return fmt.Errorf("load connect runtime: %w", err)
	}
	status := saved
	prefix := "last recorded "
	verification := "unverified; saved facts may be stale"
	if live, err := connectstate.LiveStatus(ctx, stateDir, saved); err == nil {
		status, prefix, verification = live, "", "verified through local API"
	}
	_, err = fmt.Fprintf(stdout, "connect runtime: %s\n%sprocess running: %t (PID %d)\n%slocal API listening: %t (%s)\n%stunnel: %s\nruntime updated: %s\n", verification, prefix, status.ProcessRunning, status.PID, prefix, status.LocalAPI.Listening, status.LocalAPI.Address, prefix, status.TunnelState, status.UpdatedAt.Format(time.RFC3339Nano))
	return err
}

func absolutePath(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("path is required")
	}
	return filepath.Abs(path)
}

func hasDaemonPathFlag(args []string) bool {
	for _, arg := range args {
		if arg == "--credentials-file" || arg == "--workspace" || arg == "--state-dir" ||
			strings.HasPrefix(arg, "--credentials-file=") || strings.HasPrefix(arg, "--workspace=") || strings.HasPrefix(arg, "--state-dir=") {
			return true
		}
	}
	return false
}

func optionsFromDaemonConfig(config daemon.Config) (connectOptions, error) {
	args := []string{"--credentials-file", config.CredentialsFile, "--workspace", config.Workspace, "--state-dir", config.StateDir}
	args = append(args, config.ExtraArgs...)
	return parseConnectOptions(args, io.Discard)
}
