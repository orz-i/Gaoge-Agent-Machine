//go:build windows

package machine

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func resolveWSLCExecutable(override string) (string, error) {
	if strings.TrimSpace(override) != "" {
		return exec.LookPath(override)
	}
	if p, err := exec.LookPath("wslc.exe"); err == nil {
		return p, nil
	}
	fallback := filepath.Join(os.Getenv("ProgramFiles"), "WSL", "wslc.exe")
	if info, err := os.Stat(fallback); err == nil && !info.IsDir() {
		return fallback, nil
	}
	return "", fmt.Errorf("wslc.exe not found; install WSL >= %d.%d.%d", minWSLCMinMajor, minWSLCMinMinor, minWSLCMinPatch)
}

// OpenWSLC validates that wslc.exe (>= 2.9.3) is installed on Windows and
// returns a WSLC container backend.
func OpenWSLC(opts WSLCOptions) (*WSLC, error) {
	return openWSLCWithScope(opts, "")
}

// OpenScopedWSLC limits resource access to GAM WSLC containers and workspaces
// carrying the exact scope label.
func OpenScopedWSLC(opts WSLCOptions, scope string) (*WSLC, error) {
	if err := validateContainerScope(scope); err != nil {
		return nil, err
	}
	return openWSLCWithScope(opts, scope)
}

func openWSLCWithScope(opts WSLCOptions, scope string) (*WSLC, error) {
	exe, err := resolveWSLCExecutable(opts.Executable)
	if err != nil {
		return nil, err
	}
	w, err := newWSLC(&osWSLCRunner{executable: exe}, opts, scope)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := w.checkVersion(ctx); err != nil {
		return nil, err
	}
	return w, nil
}
