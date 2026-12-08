package tunnel_test

import (
	"testing"

	"golang.org/x/sys/windows"
)

func watchTunnelProcess(t *testing.T, pid int) func() {
	t.Helper()
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		t.Fatalf("open live PTY process %d: %v", pid, err)
	}
	t.Cleanup(func() {
		if err := windows.CloseHandle(handle); err != nil {
			t.Error(err)
		}
	})
	return func() {
		t.Helper()
		if event, err := windows.WaitForSingleObject(handle, 3000); err != nil || event != windows.WAIT_OBJECT_0 {
			t.Fatalf("PTY process %d survived stream cleanup: event=%d, error=%v", pid, event, err)
		}
	}
}
