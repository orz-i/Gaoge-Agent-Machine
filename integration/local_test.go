package integration

import (
	"runtime"
	"strings"
	"testing"
)

// localScript returns a local Machine command: posix runs in /bin/sh, and
// windows in cmd.exe with delayed expansion (!var!) enabled.
func localScript(posix, windows string) []string {
	return machineScript(runtime.GOOS, posix, windows)
}

// machineScript returns a command for a Machine running operating system
// goos, which may differ from the host (a Linux guest or remote node).
func machineScript(goos, posix, windows string) []string {
	if goos == "windows" {
		return []string{"cmd", "/d", "/v:on", "/c", windows}
	}
	return []string{"/bin/sh", "-c", posix}
}

// localOperationsUnsupported reports, and logs, a local durable Operation
// submit rejected because the host has no detached worker yet (Windows before
// GAM-17). Any other result, including success, is left to the caller.
func localOperationsUnsupported(t *testing.T, err error) bool {
	t.Helper()
	if runtime.GOOS != "windows" || err == nil || !strings.Contains(err.Error(), "not supported on this platform yet") {
		return false
	}
	t.Logf("local durable Operations not available on this host: %v", err)
	return true
}
