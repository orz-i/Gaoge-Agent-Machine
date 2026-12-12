//go:build !windows

package machine

import (
	"context"
	"errors"
	"testing"
)

func TestHostDesktopUnsupportedPlatform(t *testing.T) {
	if HostDesktopAvailable() {
		t.Fatal("host desktop available outside Windows")
	}
	if _, err := StartHostDesktop(context.Background(), HostDesktopOptions{}); !errors.Is(err, ErrHostDesktopUnsupported) {
		t.Fatalf("unsupported host: %v", err)
	}
}
