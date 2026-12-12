package machine

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// DiscoverBrowserExecutable finds an installed Chromium browser. An absent or
// invalid installation simply leaves browser support disabled.
func DiscoverBrowserExecutable() string {
	return discoverBrowserExecutable(runtime.GOOS, os.Getenv, exec.LookPath)
}

func discoverBrowserExecutable(goos string, getenv func(string) string, lookPath func(string) (string, error)) string {
	if path := discoveredBrowserPath(getenv("GAM_BROWSER_EXECUTABLE")); path != "" {
		return path
	}
	if goos == "linux" {
		if path := lookupBrowserExecutable(linuxBrowserNames, lookPath); path != "" {
			return path
		}
	}
	for _, candidate := range browserInstallPaths(goos, getenv) {
		if path := discoveredBrowserPath(candidate); path != "" {
			return path
		}
	}
	return lookupBrowserExecutable([]string{"chrome", "google-chrome", "msedge", "chromium", "chromium-browser", "brave-browser"}, lookPath)
}

func discoveredBrowserPath(path string) string {
	if path == "" {
		return ""
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return ""
	}
	info, err := os.Stat(abs)
	if err == nil && info.Mode().IsRegular() && browserExecutable(abs, info) {
		return abs
	}
	return ""
}

func lookupBrowserExecutable(names []string, lookPath func(string) (string, error)) string {
	for _, name := range names {
		if candidate, err := lookPath(name); err == nil {
			if path := discoveredBrowserPath(candidate); path != "" {
				return path
			}
		}
	}
	return ""
}

var linuxBrowserNames = []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser", "microsoft-edge", "brave-browser"}

func browserInstallPaths(goos string, getenv func(string) string) []string {
	var paths []string
	switch goos {
	case "windows":
		for _, env := range []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"} {
			if root := getenv(env); root != "" {
				for _, parts := range [][]string{
					{"Google", "Chrome", "Application", "chrome.exe"},
					{"Microsoft", "Edge", "Application", "msedge.exe"},
					{"Chromium", "Application", "chrome.exe"},
					{"BraveSoftware", "Brave-Browser", "Application", "brave.exe"},
				} {
					paths = append(paths, filepath.Join(append([]string{root}, parts...)...))
				}
			}
		}
	case "darwin":
		paths = []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
			"/Applications/Brave Browser.app/Contents/MacOS/Brave Browser",
		}
	case "linux":
		for _, name := range linuxBrowserNames {
			for _, root := range []string{"/usr/bin", "/usr/local/bin", "/opt/bin", "/snap/bin"} {
				paths = append(paths, filepath.Join(root, name))
			}
		}
	}
	return paths
}
