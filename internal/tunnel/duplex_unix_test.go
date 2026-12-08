//go:build darwin || linux

package tunnel_test

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

func watchTunnelProcess(t *testing.T, pid int) func() {
	t.Helper()
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("find live PTY process %d: %v", pid, err)
	}
	return func() {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for {
			if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
				return
			}
			if runtime.GOOS == "linux" {
				// An orphan zombie has exited; its reaping belongs to init.
				data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
				if errors.Is(err, os.ErrNotExist) || (err == nil && strings.Contains(string(data), ") Z ")) {
					return
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("PTY process %d survived stream cleanup", pid)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}
