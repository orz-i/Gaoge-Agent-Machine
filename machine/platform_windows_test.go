package machine

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestWindowsBrowserExecutable(t *testing.T) {
	dir := t.TempDir()
	for name, want := range map[string]bool{"chrome.exe": true, "msedge.EXE": true, "chrome": false, "chrome.cmd": false} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := browserExecutable(path, info); got != want {
			t.Errorf("%s: got %t, want %t", name, got, want)
		}
	}
	if _, err := OpenBrowser(context.Background(), filepath.Join(dir, "chrome")); err == nil {
		t.Fatal("accepted a browser executable without .exe")
	}
}
