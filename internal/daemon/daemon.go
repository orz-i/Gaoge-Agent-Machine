// Package daemon manages the current user's GAM connect background service.
package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/desktopauth"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

const (
	LinuxUnitName = "gam-connect.service"
	LaunchdLabel  = "io.gaoge.gam.connect"
	WindowsTask   = "GaogeAgentMachineConnect"
)

// Config contains only settings that may be retained by a background service.
type Config struct {
	Executable      string
	CredentialsFile string
	Workspace       string
	StateDir        string
	LocalOnly       bool            `json:"localOnly,omitempty"`
	Runtime         *RuntimeOptions `json:"runtime,omitempty"`
}

// LogPath returns the shared output log path used by the service launchers.
func (c Config) LogPath() string { return filepath.Join(c.StateDir, "gam-connect.log") }

func (c Config) validate() error {
	paths := []string{c.Executable, c.Workspace, c.StateDir}
	if !c.LocalOnly || c.CredentialsFile != "" {
		paths = append(paths, c.CredentialsFile)
	}
	for _, value := range paths {
		if value == "" || invalidArgument(value) {
			return errors.New("daemon executable, workspace and state directory are required valid paths")
		}
	}
	if c.Runtime == nil {
		return errors.New("daemon configuration requires typed runtime settings")
	}
	values, err := validateRuntimeOptions(c.Runtime)
	if err != nil {
		return err
	}
	for _, value := range values {
		if invalidArgument(value) {
			return errors.New("daemon arguments cannot contain NUL or newline characters")
		}
	}
	return nil
}

func validateRuntimeOptions(r *RuntimeOptions) ([]string, error) {
	if r.DesktopPolicyFile != "" && !filepath.IsAbs(r.DesktopPolicyFile) {
		return nil, errors.New("daemon desktop policy path must be absolute")
	}
	if r.MobilePolicyFile != "" && !filepath.IsAbs(r.MobilePolicyFile) {
		return nil, errors.New("daemon mobile policy path must be absolute")
	}
	values := []string{
		r.LocalListen, r.ContainerRuntime, r.DockerScope, r.DockerHost, r.BrowserExecutable, r.WSLCSession,
		r.DesktopPolicyFile, r.ADBExecutable, r.AndroidAgentJAR, r.AndroidGuestDir, r.EmulatorExecutable, r.MobilePolicyFile,
	}
	values = append(values, r.AllowedImages...)
	values = append(values, r.BrowserOrigins...)
	return values, nil
}

func invalidArgument(value string) bool {
	return !utf8.ValidString(value) || strings.ContainsFunc(value, unicode.IsControl)
}

// serviceArgs is the only launch contract for managed GAM processes.
func serviceArgs(configPath string) []string {
	return []string{"daemon", "run", "--config", configPath}
}

// RenderSystemdUnit returns a user unit without touching the host filesystem.
func RenderSystemdUnit(c Config, configPath string) ([]byte, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	if configPath == "" || invalidArgument(configPath) {
		return nil, errors.New("invalid daemon configuration path")
	}
	args := append([]string{c.Executable}, serviceArgs(configPath)...)
	var command strings.Builder
	for i, arg := range args {
		if i > 0 {
			command.WriteByte(' ')
		}
		command.WriteString(systemdQuote(arg))
	}
	logPath := systemdQuote("append:" + c.LogPath())
	unit := fmt.Sprintf("[Unit]\nDescription=GAM connect user service\nAfter=network-online.target\n\n[Service]\nType=simple\nExecStart=%s\nRestart=on-failure\nRestartSec=5\nKillMode=process\nStandardOutput=%s\nStandardError=%s\n\n[Install]\nWantedBy=default.target\n", command.String(), logPath, logPath)
	return []byte(unit), nil
}

func systemdQuote(value string) string {
	value = strings.ReplaceAll(value, "%", "%%")
	value = strings.ReplaceAll(value, "$", "$$")
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, `"`, `\"`)
	return `"` + value + `"`
}

// RenderLaunchdPlist returns a LaunchAgent plist without touching the host filesystem.
func RenderLaunchdPlist(c Config, configPath string) ([]byte, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	if configPath == "" || invalidArgument(configPath) {
		return nil, errors.New("invalid daemon configuration path")
	}
	var out strings.Builder
	out.WriteString("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n<plist version=\"1.0\">\n<dict>\n")
	writePlistString(&out, "Label", LaunchdLabel)
	out.WriteString("<key>ProgramArguments</key>\n<array>\n")
	for _, arg := range append([]string{c.Executable}, serviceArgs(configPath)...) {
		writePlistString(&out, "", arg)
	}
	out.WriteString("</array>\n<key>RunAtLoad</key>\n<true/>\n<key>KeepAlive</key>\n<true/>\n<key>AbandonProcessGroup</key>\n<true/>\n")
	writePlistString(&out, "StandardOutPath", c.LogPath())
	writePlistString(&out, "StandardErrorPath", c.LogPath())
	out.WriteString("</dict>\n</plist>\n")
	return []byte(out.String()), nil
}

func writePlistString(out *strings.Builder, key, value string) {
	if key != "" {
		out.WriteString("<key>")
		out.WriteString(html.EscapeString(key))
		out.WriteString("</key>\n")
	}
	out.WriteString("<string>")
	out.WriteString(html.EscapeString(value))
	out.WriteString("</string>\n")
}

func powershellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }

// CommandRunner is injectable so tests never modify operating-system services.
type CommandRunner interface {
	Run(ctx context.Context, executable string, args ...string) ([]byte, error)
}

// ExecRunner executes a host service manager command and captures its output.
type ExecRunner struct{}

func (ExecRunner) Run(ctx context.Context, executable string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, executable, args...)
	configureCommand(cmd)
	output, err := cmd.CombinedOutput()
	if err == nil {
		return output, nil
	}
	return output, &CommandError{Executable: executable, Output: output, Err: err}
}

// CommandError identifies a failed external command without echoing arguments.
type CommandError struct {
	Executable string
	Output     []byte
	Err        error
}

func (e *CommandError) Error() string { return fmt.Sprintf("%s: %v", e.Executable, e.Err) }
func (e *CommandError) Unwrap() error { return e.Err }

// ManagerOptions allows the manager's paths and target OS to be fixed in tests.
type ManagerOptions struct {
	GOOS          string
	HomeDir       string
	ConfigHome    string
	UserConfigDir string
	UID           string
	Runner        CommandRunner
}

// Manager installs and controls one user-level connect service.
type Manager struct{ options ManagerOptions }

// NewManager fills host-specific defaults while keeping command execution injectable.
func NewManager(options ManagerOptions) (*Manager, error) {
	if options.GOOS == "" {
		options.GOOS = runtime.GOOS
	}
	if options.GOOS != "linux" && options.GOOS != "darwin" && options.GOOS != "windows" {
		return nil, fmt.Errorf("background services are unsupported on %s", options.GOOS)
	}
	if err := fillManagerDirs(&options); err != nil {
		return nil, err
	}
	if options.GOOS == "darwin" {
		if err := resolveDarwinUID(&options); err != nil {
			return nil, err
		}
	}
	if options.Runner == nil {
		options.Runner = ExecRunner{}
	}
	return &Manager{options: options}, nil
}

func fillManagerDirs(options *ManagerOptions) error {
	if options.HomeDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		options.HomeDir = home
	}
	if options.ConfigHome == "" {
		options.ConfigHome = os.Getenv("XDG_CONFIG_HOME")
		if options.ConfigHome == "" {
			options.ConfigHome = filepath.Join(options.HomeDir, ".config")
		}
	}
	if options.UserConfigDir == "" {
		config, err := os.UserConfigDir()
		if err != nil {
			return err
		}
		options.UserConfigDir = config
	}
	return nil
}

func resolveDarwinUID(options *ManagerOptions) error {
	if options.UID == "" {
		output, err := exec.Command("id", "-u").Output()
		if err == nil {
			options.UID = strings.TrimSpace(string(output))
		}
	}
	if uid, err := strconv.Atoi(options.UID); err != nil || uid < 0 {
		return errors.New("current user ID is required for launchd")
	}
	return nil
}

// Status describes whether the service definition exists and its live state.
type Status struct {
	Installed bool
	Running   bool
	Path      string
	LogPath   string
	Config    *Config
}

// Install writes an owner-only definition and enables/starts the user service.
func (m *Manager) Install(ctx context.Context, c Config) error {
	if err := c.validate(); err != nil {
		return err
	}
	if err := m.checkDefinitionPaths(c); err != nil {
		return err
	}
	if m.options.GOOS == "windows" {
		if err := m.prepareWindowsReplacement(ctx); err != nil {
			return err
		}
	}
	if err := platform.MkdirAllPrivate(c.StateDir); err != nil {
		return err
	}
	if err := platform.CheckPrivateDir(c.StateDir); err != nil {
		return errors.New("daemon state directory must be private: " + platform.NotPrivateReason(err, "0700"))
	}
	if err := ensurePrivateLog(c.LogPath()); err != nil {
		return err
	}
	if err := m.saveConfig(c); err != nil {
		return err
	}
	var err error
	switch m.options.GOOS {
	case "linux":
		err = m.installLinux(ctx, c)
	case "darwin":
		err = m.installDarwin(ctx, c)
	case "windows":
		err = m.installWindows(ctx, c)
	default:
		return platform.ErrUnsupported
	}
	if err != nil {
		return err
	}
	return nil
}

func (m *Manager) checkDefinitionPaths(c Config) error {
	// Every launcher now consumes the private config on every start. Neither
	// the config nor the launcher may be writable through a machine workspace.
	paths := []string{m.configPath()}
	switch m.options.GOOS {
	case "linux":
		paths = append(paths, m.linuxUnitPath())
	case "darwin":
		paths = append(paths, m.launchdPlistPath())
	}
	for _, path := range paths {
		if err := desktopauth.CheckLocation(path, c.Workspace); err != nil {
			return fmt.Errorf("daemon definition %s: %w", path, err)
		}
	}
	return nil
}

func ensurePrivateLog(path string) error {
	f, err := platform.CreatePrivateFile(path)
	if errors.Is(err, os.ErrExist) {
		f, err = os.Open(path)
	}
	if err != nil {
		return err
	}
	return errors.Join(platform.CheckPrivateFile(f), f.Close())
}

func (m *Manager) installLinux(ctx context.Context, c Config) error {
	data, err := RenderSystemdUnit(c, m.configPath())
	if err != nil {
		return err
	}
	path := m.linuxUnitPath()
	if err := platform.WritePrivateFile(path, data); err != nil {
		return err
	}
	if _, err := m.options.Runner.Run(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
		return fmt.Errorf("reload systemd user units: %w", err)
	}
	if _, err := m.options.Runner.Run(ctx, "systemctl", "--user", "enable", "--now", LinuxUnitName); err != nil {
		return fmt.Errorf("enable GAM connect service: %w", err)
	}
	// enable --now does not restart an already running unit after an update.
	_, err = m.options.Runner.Run(ctx, "systemctl", "--user", "restart", LinuxUnitName)
	return err
}

func (m *Manager) installDarwin(ctx context.Context, c Config) error {
	if err := m.bootoutLaunchd(ctx); err != nil {
		return err
	}
	data, err := RenderLaunchdPlist(c, m.configPath())
	if err != nil {
		return err
	}
	path := m.launchdPlistPath()
	if err := platform.WritePrivateFile(path, data); err != nil {
		return err
	}
	if _, err := m.options.Runner.Run(ctx, "launchctl", "bootstrap", m.launchdDomain(), path); err != nil {
		return fmt.Errorf("start GAM connect LaunchAgent: %w", err)
	}
	return nil
}

// Uninstall stops and removes the service definition but leaves credentials intact.
func (m *Manager) Uninstall(ctx context.Context) error {
	var err error
	switch m.options.GOOS {
	case "linux":
		err = m.uninstallLinux(ctx)
	case "darwin":
		err = m.uninstallDarwin(ctx)
	case "windows":
		err = m.uninstallWindows(ctx)
	default:
		return platform.ErrUnsupported
	}
	if err != nil {
		return err
	}
	return removeIfPresent(m.configPath())
}

func (m *Manager) uninstallLinux(ctx context.Context) error {
	path := m.linuxUnitPath()
	if !fileExists(path) {
		return nil
	}
	if _, err := m.options.Runner.Run(ctx, "systemctl", "--user", "disable", "--now", LinuxUnitName); err != nil {
		return fmt.Errorf("stop GAM connect service: %w", err)
	}
	if err := removeIfPresent(path); err != nil {
		return err
	}
	if _, err := m.options.Runner.Run(ctx, "systemctl", "--user", "daemon-reload"); err != nil {
		return fmt.Errorf("reload systemd user units: %w", err)
	}
	return nil
}

func (m *Manager) uninstallDarwin(ctx context.Context) error {
	if err := m.bootoutLaunchd(ctx); err != nil {
		return err
	}
	return removeIfPresent(m.launchdPlistPath())
}

func (m *Manager) uninstallWindows(ctx context.Context) error {
	status, err := m.windowsStatus(ctx)
	if err != nil {
		return err
	}
	if status.Installed {
		config, loadErr := m.loadConfig()
		if loadErr != nil {
			return loadErr
		}
		if err := m.requireDirectWindowsTask(ctx, config); err != nil {
			return err
		}
		if status.Running {
			if err := m.stopWindows(ctx, config); err != nil {
				return err
			}
		}
		if _, err := m.options.Runner.Run(ctx, "schtasks.exe", "/Delete", "/TN", WindowsTask, "/F"); err != nil {
			return fmt.Errorf("remove GAM connect task: %w", err)
		}
	}
	config, err := m.loadConfig()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil {
		if err := removeIfPresent(filepath.Join(config.StateDir, "run-gam-connect.ps1")); err != nil {
			return err
		}
		if err := removeIfPresent(filepath.Join(config.StateDir, "run-gam-connect.cmd")); err != nil {
			return err
		}
	}
	return nil
}

// Inspect reports service installation and running state.
func (m *Manager) Inspect(ctx context.Context) (Status, error) {
	var status Status
	var err error
	switch m.options.GOOS {
	case "linux":
		status, err = m.inspectFileService(ctx, m.linuxUnitPath(), "systemctl", "--user", "is-active", LinuxUnitName)
	case "darwin":
		status, err = m.inspectLaunchd(ctx)
	case "windows":
		status, err = m.windowsStatus(ctx)
	default:
		return Status{}, platform.ErrUnsupported
	}
	if err != nil {
		return status, err
	}
	config, err := m.loadConfig()
	if errors.Is(err, os.ErrNotExist) {
		return status, nil
	}
	if err != nil {
		return status, err
	}
	status.Config = &config
	status.LogPath = config.LogPath()
	return status, nil
}

func (m *Manager) inspectFileService(ctx context.Context, path string, executable string, args ...string) (Status, error) {
	status := Status{Installed: fileExists(path), Path: path}
	if !status.Installed {
		return status, nil
	}
	output, err := m.options.Runner.Run(ctx, executable, args...)
	if err == nil {
		status.Running = strings.TrimSpace(string(output)) == "active"
		return status, nil
	}
	if expectedInactive(err, output) {
		return status, nil
	}
	return status, fmt.Errorf("inspect GAM connect service: %w", err)
}

func (m *Manager) inspectLaunchd(ctx context.Context) (Status, error) {
	path := m.launchdPlistPath()
	status := Status{Installed: fileExists(path), Path: path}
	if !status.Installed {
		return status, nil
	}
	output, err := m.options.Runner.Run(ctx, "launchctl", "print", m.launchdService())
	if err == nil {
		status.Running = bytes.Contains(output, []byte("state = running"))
		return status, nil
	}
	if launchdNotLoaded(err, output) {
		return status, nil
	}
	return status, fmt.Errorf("inspect GAM connect LaunchAgent: %w", err)
}

func expectedInactive(err error, output []byte) bool {
	state := strings.TrimSpace(string(output))
	if state == "inactive" || state == "failed" || state == "unknown" || state == "deactivating" || state == "activating" {
		return true
	}
	return false
}

func launchdNotLoaded(err error, output []byte) bool {
	var commandErr *CommandError
	if errors.As(err, &commandErr) && len(commandErr.Output) > 0 {
		output = commandErr.Output
	}
	message := strings.ToLower(string(output))
	if strings.Contains(message, "could not find service") || strings.Contains(message, "service not found") || strings.Contains(message, "no such process") {
		return true
	}
	return false
}

func (m *Manager) bootoutLaunchd(ctx context.Context) error {
	output, err := m.options.Runner.Run(ctx, "launchctl", "bootout", m.launchdService())
	if err == nil || launchdNotLoaded(err, output) {
		return nil
	}
	return fmt.Errorf("stop GAM connect LaunchAgent: %w", err)
}

func (m *Manager) windowsStatus(ctx context.Context) (Status, error) {
	status := Status{Path: WindowsTask}
	output, err := m.options.Runner.Run(ctx, "powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", windowsTaskStateCommand)
	if err != nil {
		return status, fmt.Errorf("inspect GAM connect task: %w", err)
	}
	state := strings.TrimSpace(string(output))
	if state == "missing" || state == "" {
		return status, nil
	}
	status.Installed = true
	status.Running = state == "Running"
	return status, nil
}

const windowsTaskStateCommand = "$ErrorActionPreference = 'Stop'; $task = Get-ScheduledTask -TaskName 'GaogeAgentMachineConnect' -ErrorAction SilentlyContinue; if ($null -eq $task) { 'missing' } else { $scheduler = New-Object -ComObject Schedule.Service; $scheduler.Connect(); if ($scheduler.GetFolder('\\').GetTask('GaogeAgentMachineConnect').GetInstances(0).Count -gt 0) { 'Running' } else { [string]$task.State } }"

func (m *Manager) linuxUnitPath() string {
	return filepath.Join(m.options.ConfigHome, "systemd", "user", LinuxUnitName)
}

func (m *Manager) launchdPlistPath() string {
	return filepath.Join(m.options.HomeDir, "Library", "LaunchAgents", LaunchdLabel+".plist")
}

func (m *Manager) launchdDomain() string  { return "gui/" + m.options.UID }
func (m *Manager) launchdService() string { return m.launchdDomain() + "/" + LaunchdLabel }

func fileExists(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular()
}

func removeIfPresent(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
