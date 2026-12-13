package browser

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func discoveryFixture(t *testing.T, parts ...string) string {
	t.Helper()
	path := filepath.Join(parts...)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("browser fixture"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDiscoverBrowserExecutable(t *testing.T) {
	dir := t.TempDir()
	valid := discoveryFixture(t, dir, "browser.exe")
	missing := func(string) (string, error) { return "", errors.New("not installed") }
	for _, tc := range []struct{ name, override, path, want string }{
		{"override first", valid, "", valid},
		{"invalid override falls back", filepath.Join(dir, "missing.exe"), valid, valid},
		{"directory rejected", dir, "", ""},
		{"missing", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			getenv := func(key string) string {
				if key == "GAM_BROWSER_EXECUTABLE" {
					return tc.override
				}
				return ""
			}
			lookup := missing
			if tc.path != "" {
				lookup = func(name string) (string, error) {
					if name == "chrome" {
						return tc.path, nil
					}
					return missing(name)
				}
			}
			if got := discoverBrowserExecutable("unknown", getenv, lookup); got != tc.want {
				t.Fatalf("discovered %q, want %q", got, tc.want)
			}
		})
	}
	t.Setenv("GAM_BROWSER_EXECUTABLE", valid)
	if got := DiscoverBrowserExecutable(); got != valid {
		t.Fatalf("environment override = %q", got)
	}
}

func TestBrowserDiscoveryWindowsInstallLocations(t *testing.T) {
	for _, env := range []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"} {
		for _, parts := range [][]string{{"Google", "Chrome", "Application", "chrome.exe"}, {"Microsoft", "Edge", "Application", "msedge.exe"}, {"Chromium", "Application", "chrome.exe"}, {"BraveSoftware", "Brave-Browser", "Application", "brave.exe"}} {
			t.Run(env+"/"+parts[0], func(t *testing.T) {
				root := t.TempDir()
				want := discoveryFixture(t, append([]string{root}, parts...)...)
				got := discoverBrowserExecutable("windows", func(key string) string {
					if key == env {
						return root
					}
					return ""
				}, func(string) (string, error) { return "", os.ErrNotExist })
				if got != want {
					t.Fatalf("discovered %q, want %q", got, want)
				}
			})
		}
	}
}

func TestBrowserDiscoveryRejectsNonExecutableAndFindsLinuxNames(t *testing.T) {
	path := discoveryFixture(t, t.TempDir(), "not-executable.txt")
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	got := discoverBrowserExecutable("unknown", func(string) string { return path }, func(string) (string, error) { return path, nil })
	if got != "" {
		t.Fatalf("accepted non-executable %q on %s", got, runtime.GOOS)
	}
	valid := discoveryFixture(t, t.TempDir(), "edge.exe")
	got = discoverBrowserExecutable("linux", func(string) string { return "" }, func(name string) (string, error) {
		if name == "microsoft-edge" {
			return valid, nil
		}
		return "", os.ErrNotExist
	})
	if got != valid {
		t.Fatalf("Linux lookup = %q", got)
	}
}
