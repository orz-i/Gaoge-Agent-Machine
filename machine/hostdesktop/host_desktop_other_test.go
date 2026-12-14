//go:build !windows && !darwin

package hostdesktop

import (
	"context"
	"errors"
	"testing"
)

func TestHostDesktopUnsupportedPlatform(t *testing.T) {
	if HostDesktopAvailable() {
		t.Fatal("host desktop available on an unsupported platform")
	}
	if _, err := StartHostDesktop(context.Background(), HostDesktopOptions{}); !errors.Is(err, ErrHostDesktopUnsupported) {
		t.Fatalf("unsupported host: %v", err)
	}
	driver := newHostDesktopAccessibilityDriver()
	if driver.info().Supported {
		t.Fatal("accessibility reported supported on an unsupported platform")
	}
	if err := driver.close(); err != nil {
		t.Fatal(err)
	}
}
