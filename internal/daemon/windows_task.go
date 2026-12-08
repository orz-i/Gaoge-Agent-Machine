package daemon

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf16"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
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

func (m *Manager) installWindows(ctx context.Context, c Config) error {
	wrapper, err := RenderWindowsWrapper(c)
	if err != nil {
		return err
	}
	if err := platform.WritePrivateFile(filepath.Join(c.StateDir, "run-gam-connect.ps1"), append([]byte{0xef, 0xbb, 0xbf}, wrapper...)); err != nil {
		return err
	}
	script := renderWindowsRegistration(c)
	if _, err := m.options.Runner.Run(ctx, "powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-EncodedCommand", encodePowerShell(script)); err != nil {
		return fmt.Errorf("register GAM connect logon task: %w", err)
	}
	return nil
}

func renderWindowsRegistration(c Config) string {
	// Register-ScheduledTask accepts a separate action and argument string, avoiding
	// schtasks /TR's 261-character limit. The encoded launcher also avoids shell
	// interpolation of a user-selected state directory.
	launcher := fmt.Sprintf("& %s; exit $LASTEXITCODE", powershellQuote(filepath.Join(c.StateDir, "run-gam-connect.ps1")))
	arguments := "-NoLogo -NoProfile -NonInteractive -WindowStyle Hidden -ExecutionPolicy Bypass -EncodedCommand " + encodePowerShell(launcher)
	return fmt.Sprintf(`$ErrorActionPreference = 'Stop'
$user = [Security.Principal.WindowsIdentity]::GetCurrent().Name
$existing = Get-ScheduledTask -TaskName '%s' -ErrorAction SilentlyContinue
if ($existing -and $existing.State -eq 'Running') { Stop-ScheduledTask -InputObject $existing }
$action = New-ScheduledTaskAction -Execute (Join-Path $PSHOME 'powershell.exe') -Argument %s
$trigger = New-ScheduledTaskTrigger -AtLogOn -User $user
$principal = New-ScheduledTaskPrincipal -UserId $user -LogonType Interactive -RunLevel Limited
$settings = New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -MultipleInstances IgnoreNew -RestartCount 999 -RestartInterval (New-TimeSpan -Minutes 1) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries
$task = New-ScheduledTask -Action $action -Trigger $trigger -Principal $principal -Settings $settings -Description 'GAM connect user service'
Register-ScheduledTask -TaskName '%s' -InputObject $task -Force | Out-Null
Start-ScheduledTask -TaskName '%s'
`, WindowsTask, powershellQuote(arguments), WindowsTask, WindowsTask)
}
