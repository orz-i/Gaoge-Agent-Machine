package integration

import "runtime"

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
