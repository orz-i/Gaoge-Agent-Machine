//go:build !windows && !darwin

package hostdesktop

import (
	"context"
	"errors"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/desktop"
)

func TestStrictHostUnsupportedPlatform(t *testing.T) {
	d, err := Discover(t.Context(), func(string) bool { return true })
	if err != nil || d.Validate() != nil || d.Displays == nil || len(d.Capabilities)+len(d.Displays)+len(d.Desktops) != 0 {
		t.Fatalf("unexpected discovery %+v, %v", d, err)
	}
	s, _, err := StartStrict(t.Context(), desktop.Options{})
	if s != nil || !errors.Is(err, ErrHostDesktopUnsupported) || !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Fatalf("unexpected session %v, %v", s, err)
	}
}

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
