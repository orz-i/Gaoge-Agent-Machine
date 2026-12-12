package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/connectstate"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/daemon"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/server"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/tunnel"
)

func runDaemon(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	return runDaemonWithManager(ctx, args, stdout, stderr, nil)
}

func runDaemonWithManager(ctx context.Context, args []string, stdout, stderr io.Writer, manager *daemon.Manager) error {
	if len(args) == 0 || args[0] == "--help" || args[0] == "help" {
		_, err := fmt.Fprintln(stdout, "usage: gam daemon install [--local-only] [connect options] | <start|stop|restart|uninstall> | status [--json]\nControl and status use the saved service configuration.")
		return err
	}
	action := args[0]
	if action == "run" {
		return runDaemonService(ctx, args[1:], stdout, stderr)
	}
	if !validDaemonAction(action) {
		return fmt.Errorf("unknown daemon action %q", action)
	}
	opts, jsonOutput, err := loadDaemonRuntimeOptions(action, args[1:], stderr, &manager)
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
	case "start", "stop", "restart":
		return runDaemonControl(ctx, action, stdout, manager)
	default:
		if jsonOutput {
			return runDaemonJSONStatus(ctx, stdout, opts, manager)
		}
		return runDaemonStatus(ctx, stdout, opts, manager)
	}
}

func validDaemonAction(action string) bool {
	switch action {
	case "install", "uninstall", "status", "start", "stop", "restart":
		return true
	default:
		return false
	}
}

func loadDaemonRuntimeOptions(action string, args []string, stderr io.Writer, manager **daemon.Manager) (connectOptions, bool, error) {
	var jsonOutput bool
	opts, err := parseConnectFlags(args, stderr, &jsonOutput)
	if err != nil {
		return opts, false, err
	}
	if jsonOutput && action != "status" {
		return opts, false, errors.New("--json is only supported by gam daemon status")
	}
	if !validDaemonActionArgs(action, args) {
		return opts, false, errors.New("daemon control and status use saved configuration; connect options are only accepted by daemon install")
	}
	if opts.pair != "" || opts.serverURL != "" || opts.name != "" {
		return opts, false, errors.New("daemon commands do not pair; use gam connect --pair first")
	}
	if *manager == nil {
		*manager, err = daemon.NewManager(daemon.ManagerOptions{})
		if err != nil {
			return opts, false, err
		}
	}
	opts, err = loadSavedDaemonOptions(*manager, action, args, opts)
	if err != nil {
		return opts, false, err
	}
	opts, err = resolveConnectPathOptions(opts)
	return opts, jsonOutput, err
}

func loadSavedDaemonOptions(manager *daemon.Manager, action string, args []string, requested connectOptions) (connectOptions, error) {
	if action == "install" && hasDaemonInstallPaths(args) {
		return requested, nil
	}
	saved, err := manager.Config()
	if errors.Is(err, os.ErrNotExist) {
		return requested, nil
	}
	if err != nil {
		return requested, err
	}
	opts, err := optionsFromDaemonConfig(saved)
	if action == "install" {
		opts = mergeDaemonInstallOverrides(opts, requested, args)
	}
	return opts, err
}

func hasDaemonInstallPaths(args []string) bool {
	for _, name := range []string{"--credentials-file", "--workspace", "--state-dir"} {
		if hasDaemonOption(args, name) {
			return true
		}
	}
	return false
}

func hasDaemonOption(args []string, name string) bool {
	for _, arg := range args {
		if arg == name || strings.HasPrefix(arg, name+"=") {
			return true
		}
	}
	return false
}

func mergeDaemonInstallOverrides(saved, requested connectOptions, args []string) connectOptions {
	if hasDaemonOption(args, "--local-listen") {
		saved.localListen = requested.localListen
	}
	if hasDaemonOption(args, "--local-only") {
		saved.localOnly = requested.localOnly
	}
	if hasDaemonOption(args, "--allow-host-desktop") {
		saved.allowHostDesktop = requested.allowHostDesktop
	}
	return saved
}

func validDaemonActionArgs(action string, args []string) bool {
	if action == "install" || len(args) == 0 {
		return true
	}
	if action != "status" || len(args) != 1 {
		return false
	}
	return args[0] == "--json" || args[0] == "--json=true" || args[0] == "--json=false"
}

func runDaemonInstall(ctx context.Context, stdout io.Writer, opts connectOptions, manager *daemon.Manager) error {
	paths, err := absoluteDaemonPathsFromExecutable(opts)
	if err != nil {
		return err
	}
	opts.credentialsFile, opts.workspace, opts.stateDir = paths.credentials, paths.workspace, paths.state
	worker := paths.executable
	var credentials tunnel.Credentials
	if !opts.localOnly {
		credentials, err = tunnel.LoadCredentials(opts.credentialsFile)
		if err != nil {
			return fmt.Errorf("load tunnel credentials: %w", err)
		}
	}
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
	serviceConfig := daemon.Config{Executable: worker, CredentialsFile: opts.credentialsFile, Workspace: opts.workspace, StateDir: opts.stateDir, LocalOnly: opts.localOnly, ExtraArgs: configArgs}
	if err := manager.Install(ctx, serviceConfig); err != nil {
		return err
	}
	return writeDaemonInstalled(stdout, serviceConfig, credentials)
}

func writeDaemonInstalled(stdout io.Writer, config daemon.Config, credentials tunnel.Credentials) error {
	mode := "local-only (tunnel stopped)"
	if !config.LocalOnly {
		mode = fmt.Sprintf("Gaoge tunnel\nnode ID: %s\nserver URL: %s", credentials.NodePublicID, credentials.ServerURL)
	}
	_, err := fmt.Fprintf(stdout, "GAM background service installed and start requested\nmode: %s\nworkspace: %s\nlog: %s\n", mode, config.Workspace, config.LogPath())
	return err
}

func runDaemonControl(ctx context.Context, action string, stdout io.Writer, manager *daemon.Manager) error {
	var err error
	switch action {
	case "start":
		err = manager.Start(ctx)
	case "stop":
		err = manager.Stop(ctx)
	case "restart":
		err = manager.Restart(ctx)
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(stdout, "GAM background service %s request accepted; use daemon status to verify runtime\n", action)
	return err
}

// runDaemonService is the direct Windows task action. It stays in this process;
// the task manager can terminate GAM without leaving an unmanaged connect child.
func runDaemonService(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("daemon run", flag.ContinueOnError)
	flags.SetOutput(stderr)
	path := flags.String("config", "", "private saved daemon configuration")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *path == "" || flags.NArg() != 0 {
		return errors.New("daemon run requires --config FILE")
	}
	config, err := daemon.LoadConfig(*path)
	if err != nil {
		return err
	}
	log, err := os.OpenFile(config.LogPath(), os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if err := platform.CheckPrivateFile(log); err != nil {
		return errors.Join(err, log.Close())
	}
	err = runConnect(ctx, config.ConnectArgs()[1:], log, log)
	return errors.Join(err, log.Close())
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
	if opts.localOnly {
		_, err := fmt.Fprintln(stdout, "mode: local-only (tunnel stopped; tunnel credentials are not required)")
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

type daemonJSONStatus struct {
	Service daemonJSONService `json:"service"`
	Runtime daemonJSONRuntime `json:"runtime"`
	Mode    string            `json:"mode"`
}

type daemonJSONService struct {
	Installed bool   `json:"installed"`
	Running   bool   `json:"running"`
	Path      string `json:"path"`
	LogPath   string `json:"logPath"`
	Workspace string `json:"workspace"`
	StateDir  string `json:"stateDir"`
}

type daemonJSONRuntime struct {
	Available bool              `json:"available"`
	Verified  bool              `json:"verified"`
	Status    *v1.ConnectStatus `json:"status,omitempty"`
}

func runDaemonJSONStatus(ctx context.Context, stdout io.Writer, opts connectOptions, manager *daemon.Manager) error {
	service, err := manager.Inspect(ctx)
	if err != nil {
		return err
	}
	result := daemonJSONStatus{Service: daemonJSONService{
		Installed: service.Installed, Running: service.Running, Path: service.Path, LogPath: service.LogPath,
	}}
	if service.Config != nil {
		result.Service.Workspace = service.Config.Workspace
		result.Service.StateDir = service.Config.StateDir
		if service.Config.LocalOnly {
			result.Mode = "local-only"
		}
	}
	saved, err := connectstate.LoadRuntime(opts.stateDir)
	if err == nil {
		result.Runtime.Available = true
		result.Runtime.Status = &saved
		if live, liveErr := connectstate.LiveStatus(ctx, opts.stateDir, saved); liveErr == nil {
			result.Runtime.Verified = true
			result.Runtime.Status = &live
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("load connect runtime: %w", err)
	}
	if result.Mode == "" {
		result.Mode = "tunnel"
	}
	return json.NewEncoder(stdout).Encode(result)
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
	config.AllowHostDesktop = opts.allowHostDesktop
	if opts.dockerScope == "" {
		config.ContainerRuntime = ""
	}
	config.WSLCOptions.Session = opts.wslcSession
	config.WSLCOptions.WorkspaceVHDBytes = opts.wslcWorkspaceVHDBytes
	config.WSLCOptions.AllowUnboundedPids = opts.wslcAllowUnboundedPids
	if err := configureBrowser(&config, opts.disableBrowser); err != nil {
		return server.Config{}, err
	}
	return config, nil
}

func connectDaemonArgs(opts connectOptions, config server.Config) []string {
	args := []string{"--local-listen", opts.localListen}
	if config.AllowHostDesktop {
		args = append(args, "--allow-host-desktop")
	}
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
	if opts.disableBrowser {
		args = append(args, "--disable-browser")
	} else if config.BrowserExecutable != "" {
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

func optionsFromDaemonConfig(config daemon.Config) (connectOptions, error) {
	return parseConnectOptions(config.ConnectArgs()[1:], io.Discard)
}
