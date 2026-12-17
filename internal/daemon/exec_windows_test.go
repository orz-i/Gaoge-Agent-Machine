//go:build windows

package daemon

import (
	"context"
	"os/exec"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestConfigureCommandHidesWindowsConsole(t *testing.T) {
	cmd := exec.Command("powershell.exe", "-NoLogo")
	configureCommand(cmd)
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

func TestExecRunnerCapturesOutputWithoutConsole(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := (ExecRunner{}).Run(ctx, "cmd.exe", "/d", "/c", "echo", "ok")
	if err != nil {
		t.Fatalf("ExecRunner.Run failed: %v (%q)", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != "ok" {
		t.Fatalf("output = %q, want %q", got, "ok")
	}
}
