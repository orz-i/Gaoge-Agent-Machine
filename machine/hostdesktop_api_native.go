//go:build windows || darwin

package machine

import (
	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/hostdesktop"
)

func EnumDisplays() ([]v1.DesktopDisplay, error) { return hostdesktop.EnumDisplays() }

func ListVisibleWindows(displays []v1.DesktopDisplay) (*v1.DesktopWindow, []v1.DesktopWindow, error) {
	return hostdesktop.ListVisibleWindows(displays)
}

func FocusWindow(windowID, titleSubstring string) error {
	return hostdesktop.FocusWindow(windowID, titleSubstring)
}
