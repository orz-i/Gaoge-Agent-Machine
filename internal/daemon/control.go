package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/connectstate"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

// Start starts the saved user service without reinstalling or changing its mode.
// Success means the manager accepted the request, not that the API is live.
func (m *Manager) Start(ctx context.Context) error {
	c, err := m.controlConfig()
	if err != nil {
		return err
	}
	switch m.options.GOOS {
	case "linux":
		_, err = m.options.Runner.Run(ctx, "systemctl", "--user", "start", LinuxUnitName)
	case "darwin":
		err = m.startLaunchd(ctx)
	case "windows":
		if err = m.requireDirectWindowsTask(ctx, c); err == nil {
			_, err = m.options.Runner.Run(ctx, "powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", windowsEnableTaskCommand)
			if err == nil {
				_, err = m.options.Runner.Run(ctx, "schtasks.exe", "/Run", "/TN", WindowsTask)
			}
		}
	default:
		return platform.ErrUnsupported
	}
	if err != nil {
		return fmt.Errorf("start GAM connect service: %w", err)
	}
	return nil
}

// Stop stops only the managed user service. Its saved configuration, service
// definition and detached operation workers are retained.
func (m *Manager) Stop(ctx context.Context) error {
	c, err := m.controlConfig()
	if err != nil {
		return err
	}
	switch m.options.GOOS {
	case "linux":
		_, err = m.options.Runner.Run(ctx, "systemctl", "--user", "stop", LinuxUnitName)
	case "darwin":
		err = m.bootoutLaunchd(ctx)
	case "windows":
		err = m.stopWindows(ctx, c)
	default:
		return platform.ErrUnsupported
	}
	if err != nil {
		return fmt.Errorf("stop GAM connect service: %w", err)
	}
	return nil
}

// Restart stops the saved service before starting it in the same mode.
func (m *Manager) Restart(ctx context.Context) error {
	if err := m.Stop(ctx); err != nil {
		return err
	}
	return m.Start(ctx)
}

func (m *Manager) controlConfig() (Config, error) {
	c, err := m.loadConfig()
	if err != nil {
		return Config{}, fmt.Errorf("load saved GAM service configuration: %w", err)
	}
	var path string
	switch m.options.GOOS {
	case "linux":
		path = m.linuxUnitPath()
	case "darwin":
		path = m.launchdPlistPath()
	case "windows":
		return c, nil
	default:
		return Config{}, platform.ErrUnsupported
	}
	if !fileExists(path) {
		return Config{}, errors.New("GAM service definition is missing; use gam daemon install")
	}
	return c, nil
}

func (m *Manager) startLaunchd(ctx context.Context) error {
	output, err := m.options.Runner.Run(ctx, "launchctl", "print", m.launchdService())
	if err != nil {
		if !launchdNotLoaded(err, output) {
			return fmt.Errorf("inspect GAM connect LaunchAgent: %w", err)
		}
		_, err = m.options.Runner.Run(ctx, "launchctl", "bootstrap", m.launchdDomain(), m.launchdPlistPath())
		return err
	}
	// Do not use -k: start must leave an already running instance alone.
	_, err = m.options.Runner.Run(ctx, "launchctl", "kickstart", m.launchdService())
	return err
}

func (m *Manager) stopWindows(ctx context.Context, c Config) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := m.requireDirectWindowsTask(ctx, c); err != nil {
		return err
	}
	status, err := m.windowsStatus(ctx)
	if err != nil {
		return err
	}
	if !status.Installed {
		return errors.New("GAM scheduled task is not installed")
	}
	if _, err := m.options.Runner.Run(ctx, "powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", windowsDisableTaskCommand); err != nil {
		return fmt.Errorf("disable GAM connect task: %w", err)
	}
	if !status.Running {
		return nil
	}
	if err := connectstate.RequestShutdown(ctx, c.StateDir); err != nil {
		_, enableErr := m.options.Runner.Run(ctx, "powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", windowsEnableTaskCommand)
		return errors.Join(fmt.Errorf("request graceful GAM shutdown: %w", err), enableErr)
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		status, err = m.windowsStatus(ctx)
		if err != nil {
			return err
		}
		if !status.Running {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for GAM service shutdown: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

const (
	windowsEnableTaskCommand  = "Enable-ScheduledTask -TaskName 'GaogeAgentMachineConnect' | Out-Null"
	windowsDisableTaskCommand = "Disable-ScheduledTask -TaskName 'GaogeAgentMachineConnect' | Out-Null"
)
