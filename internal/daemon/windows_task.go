package daemon

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf16"
)

// quoteWindowsArgument follows CommandLineToArgvW's backslash/quote rules.
func quoteWindowsArgument(value string) string {
	var out strings.Builder
	out.WriteByte('"')
	slashes := 0
	for _, r := range value {
		if r == '\\' {
			slashes++
			continue
		}
		if r == '"' {
			out.WriteString(strings.Repeat(`\`, 2*slashes+1))
		} else {
			out.WriteString(strings.Repeat(`\`, slashes))
		}
		out.WriteRune(r)
		slashes = 0
	}
	out.WriteString(strings.Repeat(`\`, 2*slashes))
	out.WriteByte('"')
	return out.String()
}

func encodePowerShell(script string) string {
	words := utf16.Encode([]rune(script))
	data := make([]byte, 2*len(words))
	for i, word := range words {
		binary.LittleEndian.PutUint16(data[2*i:], word)
	}
	return base64.StdEncoding.EncodeToString(data)
}

// RenderWindowsWrapper is retained for clients that inspect legacy launchers.
// New task definitions run GAM directly and never install this wrapper.
func RenderWindowsWrapper(c Config) ([]byte, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	args := c.connectArgs()
	for i, arg := range args {
		args[i] = quoteWindowsArgument(arg)
	}
	script := fmt.Sprintf("$ErrorActionPreference = 'Stop'\n$start = New-Object System.Diagnostics.ProcessStartInfo\n$start.FileName = %s\n$start.Arguments = %s\n$start.WorkingDirectory = %s\n$start.UseShellExecute = $false\n$start.CreateNoWindow = $true\n$process = [System.Diagnostics.Process]::Start($start)\ntry {\n    $process.WaitForExit()\n    exit $process.ExitCode\n} finally {\n    $process.Dispose()\n}\n", powershellQuote(c.Executable), powershellQuote(strings.Join(args, " ")), powershellQuote(c.Workspace))
	return []byte(script), nil
}

func (m *Manager) installWindows(ctx context.Context, c Config) error {
	script := renderWindowsRegistration(c, m.configPath())
	if _, err := m.options.Runner.Run(ctx, "powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-EncodedCommand", encodePowerShell(script)); err != nil {
		return fmt.Errorf("register GAM connect logon task: %w", err)
	}
	return nil
}

func renderWindowsRegistration(c Config, configPath string) string {
	// Register-ScheduledTask accepts a separate action and argument string, avoiding
	// schtasks /TR's 261-character limit. Run GAM directly: ending a PowerShell
	// wrapper does not reliably end its GAM child. No secrets are on the argv.
	arguments := windowsServiceArguments(configPath)
	return fmt.Sprintf(`$ErrorActionPreference = 'Stop'
$user = [Security.Principal.WindowsIdentity]::GetCurrent().Name
 $action = New-ScheduledTaskAction -Execute %s -Argument %s -WorkingDirectory %s
$trigger = New-ScheduledTaskTrigger -AtLogOn -User $user
$principal = New-ScheduledTaskPrincipal -UserId $user -LogonType Interactive -RunLevel Limited
$settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -MultipleInstances IgnoreNew -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries
$task = New-ScheduledTask -Action $action -Trigger $trigger -Principal $principal -Settings $settings -Description 'GAM connect user service'
Register-ScheduledTask -TaskName '%s' -InputObject $task -Force | Out-Null
Start-ScheduledTask -TaskName '%s'
`, powershellQuote(c.Executable), powershellQuote(arguments), powershellQuote(c.Workspace), WindowsTask, WindowsTask)
}

func (m *Manager) prepareWindowsReplacement(ctx context.Context) error {
	status, err := m.windowsStatus(ctx)
	if err != nil || !status.Installed {
		return err
	}
	previous, err := m.loadConfig()
	if err != nil {
		return errors.New("cannot safely replace the installed GAM task without its saved configuration")
	}
	if err := m.requireDirectWindowsTask(ctx, previous); err != nil {
		return err
	}
	if status.Running {
		return m.stopWindows(ctx, previous)
	}
	return nil
}

func windowsServiceArguments(configPath string) string {
	return "daemon run --config " + quoteWindowsArgument(configPath)
}

// requireDirectWindowsTask refuses legacy wrapper tasks: /End can leave their
// child running. Refuse unverified legacy migration; never chase saved PIDs.
func (m *Manager) requireDirectWindowsTask(ctx context.Context, c Config) error {
	output, err := m.options.Runner.Run(ctx, "powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", windowsTaskActionCommand)
	if err != nil {
		return fmt.Errorf("inspect GAM connect task action: %w", err)
	}
	var action struct {
		Execute   string
		Arguments string
	}
	if json.Unmarshal(output, &action) != nil || !strings.EqualFold(action.Execute, c.Executable) || action.Arguments != windowsServiceArguments(m.configPath()) {
		return errors.New("unsupported GAM task action: legacy Windows wrapper services require manual migration after verifying their child has exited")
	}
	return nil
}

const windowsTaskActionCommand = "@((Get-ScheduledTask -TaskName 'GaogeAgentMachineConnect' -ErrorAction Stop).Actions) | ConvertTo-Json -Compress"
