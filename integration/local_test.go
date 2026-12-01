package integration

import (
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

// localScript returns a command for the local Machine of this host.
func localScript(posix, windows string) []string {
	return machineScript(runtime.GOOS, posix, windows)
}

// machineScript returns a command for a Machine running operating system
// goos, which may differ from the host (a Linux guest or remote node): posix
// runs in /bin/sh, windows in Windows PowerShell, which every Windows 10/11
// host has.
func machineScript(goos, posix, windows string) []string {
	if goos == "windows" {
		return []string{"powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", windows}
	}
	return []string{"/bin/sh", "-c", posix}
}

// terminalEnter is the byte sequence of the Enter key: a Windows console
// reads Enter as CR.
func terminalEnter(goos string) string {
	if goos == "windows" {
		return "\r"
	}
	return "\n"
}

var vtSequence = regexp.MustCompile("\x1b(\\[[0-9;?]*[ -/]*[@-~]|\\][^\a\x1b]*(\a|\x1b\\\\)|[@-Z\\\\-_])")

// terminalText returns terminal output with ConPTY's VT repaint sequences
// and line breaks removed on Windows; other terminals pass output through.
func terminalText(goos, out string) string {
	if goos != "windows" {
		return out
	}
	return strings.NewReplacer("\r", "", "\n", "").Replace(vtSequence.ReplaceAllString(out, ""))
}

// privateTempDir returns a new directory only the current user can access.
// Windows has no permission bits: files inherit the parent ACL, and the
// temporary directory may grant other principals, so private credentials
// must be created below a protected DACL.
func privateTempDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "private")
	if err := platform.MkdirAllPrivate(dir); err != nil {
		t.Fatal(err)
	}
	if err := platform.CheckPrivateDir(dir); err != nil {
		t.Fatal(err)
	}
	return dir
}
