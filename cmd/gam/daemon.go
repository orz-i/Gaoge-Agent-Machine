package main

import (
	"context"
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
		_, err := fmt.Fprintln(stdout, "usage: gam daemon install [--local-only] [connect options] | <start|stop|restart|uninstall> | status [--json]\nControl and status use the saved service configuration. Install with --desktop-policy-file= to clear the path and disable host desktop access.")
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
	opts, err = prepareDaemonOptions(manager, action, opts)
	if err != nil {
		return opts, false, err
	}
	opts, err = resolveConnectPathOptions(opts)
	return opts, jsonOutput, err
}

func prepareDaemonOptions(manager **daemon.Manager, action string, opts connectOptions) (connectOptions, error) {
	if *manager == nil {
		var err error
		*manager, err = daemon.NewManager(daemon.ManagerOptions{})
		if err != nil {
			return opts, err
		}
	}
	return loadSavedDaemonOptions(*manager, action, opts)
}

func loadSavedDaemonOptions(manager *daemon.Manager, action string, requested connectOptions) (connectOptions, error) {
	replace := action == "install" && (requested.daemon || requested.explicit["workspace"] || requested.explicit["credentials-file"] || requested.explicit["state-dir"])
	if replace && requested.explicit["desktop-policy-file"] && requested.explicit["mobile-policy-file"] {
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
	if replace {
		// A full reinstall must not silently drop saved policy paths.
		retainSavedPolicies(&requested, opts)
		return requested, err
	}
	if action == "install" {
		opts = mergeDaemonInstallOverrides(opts, requested)
	}
	return opts, err
}

func retainSavedPolicies(requested *connectOptions, saved connectOptions) {
	if !requested.explicit["desktop-policy-file"] {
		requested.DesktopPolicyFile = saved.DesktopPolicyFile
	}
	if !requested.explicit["mobile-policy-file"] {
		requested.MobilePolicyFile = saved.MobilePolicyFile
	}
}

func mergeDaemonInstallOverrides(saved, requested connectOptions) connectOptions {
	if requested.explicit["local-listen"] {
		saved.LocalListen = requested.LocalListen
	}
	if requested.explicit["local-only"] {
		saved.localOnly = requested.localOnly
	}
	if requested.explicit["allow-host-desktop"] {
		saved.AllowHostDesktop = requested.AllowHostDesktop
	}
	if requested.explicit["desktop-policy-file"] {
		saved.DesktopPolicyFile = requested.DesktopPolicyFile
	}
	return mergeAndroidInstallOverrides(saved, requested)
}

func mergeAndroidInstallOverrides(saved, requested connectOptions) connectOptions {
	if requested.explicit["allow-android"] {
		saved.AllowAndroid = requested.AllowAndroid
	}
	if requested.explicit["adb-executable"] {
		saved.ADBExecutable = requested.ADBExecutable
	}
	if requested.explicit["android-agent-jar"] {
		saved.AndroidAgentJAR = requested.AndroidAgentJAR
	}
	if requested.explicit["android-guest-dir"] {
		saved.AndroidGuestDir = requested.AndroidGuestDir
	}
	if requested.explicit["emulator-executable"] {
		saved.EmulatorExecutable = requested.EmulatorExecutable
	}
	if requested.explicit["mobile-policy-file"] {
		saved.MobilePolicyFile = requested.MobilePolicyFile
	}
	if requested.explicit["allow-android-root"] {
		saved.AllowAndroidRoot = requested.AllowAndroidRoot
	}
	if requested.explicit["allow-android-device-owner"] {
		saved.AllowAndroidDeviceOwner = requested.AllowAndroidDeviceOwner
	}
	if requested.explicit["allow-android-insecure-tcp"] {
		saved.AllowAndroidInsecureTCP = requested.AllowAndroidInsecureTCP
	}
	if requested.explicit["allow-android-virtual-display"] {
		saved.AllowAndroidVirtualDisplay = requested.AllowAndroidVirtualDisplay
	}
	if requested.explicit["allow-android-sandbox"] {
		saved.AllowAndroidSandbox = requested.AllowAndroidSandbox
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
	worker, err := connectWorkerPath()
	if err != nil {
		return err
	}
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
	return installConnectDaemon(ctx, stdout, worker, opts, credentials, config, manager)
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
	detachOwnConsole(&stdout, &stderr)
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
	opts, err := optionsFromDaemonConfig(config)
	if err == nil {
		opts, err = resolveConnectPathOptions(opts)
	}
	if err == nil {
		err = runConnectOptions(ctx, opts, log, log, nil)
	}
	return errors.Join(err, log.Close())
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

func (opts connectOptions) daemonConfig(worker, browserExecutable string) daemon.Config {
	runtime := opts.RuntimeOptions
	runtime.BrowserExecutable = browserExecutable // Pin the browser selected during discovery.
	return daemon.Config{
		Executable: worker, CredentialsFile: opts.credentialsFile, Workspace: opts.workspace,
		StateDir: opts.stateDir, LocalOnly: opts.localOnly, Runtime: &runtime,
	}
}

func optionsFromDaemonConfig(saved daemon.Config) (connectOptions, error) {
	var opts connectOptions
	if saved.Runtime == nil {
		return opts, errors.New("saved GAM daemon configuration requires typed runtime settings")
	}
	opts.RuntimeOptions = *saved.Runtime
	opts.workspace, opts.stateDir = saved.Workspace, saved.StateDir
	opts.explicit = map[string]bool{"workspace": true, "state-dir": true}
	opts.localOnly = saved.LocalOnly
	if !opts.localOnly {
		opts.credentialsFile = saved.CredentialsFile
	}
	err := validateConnectOptions(&opts)
	return opts, err
}
