//go:build windows

package machine

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestNewWSLCCommandHidesWindowsConsole(t *testing.T) {
	cmd := newWSLCCommand(context.Background(), "wslc.exe", []string{"version"})
	if cmd.SysProcAttr == nil {
		t.Fatal("SysProcAttr was not set")
	}
	if cmd.SysProcAttr.CreationFlags&windows.CREATE_NO_WINDOW == 0 {
		t.Fatalf("CreationFlags = %#x, want CREATE_NO_WINDOW", cmd.SysProcAttr.CreationFlags)
	}
	if !cmd.SysProcAttr.HideWindow {
		t.Fatal("HideWindow = false, want true")
	}
}

func TestOSWSLCRunnerRunsWithHiddenConsole(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	runner := &osWSLCRunner{executable: "cmd.exe"}
	code, err := runner.Run(ctx, []string{"/d", "/c", "echo", "wslc-ok"}, nil, &stdout, &stderr)
	if err != nil || code != 0 {
		t.Fatalf("Run = (%d, %v), stderr=%q", code, err, stderr.String())
	}
	if got := strings.TrimSpace(stdout.String()); got != "wslc-ok" {
		t.Fatalf("stdout = %q, want %q", got, "wslc-ok")
	}
}
