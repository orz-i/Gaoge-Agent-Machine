//go:build !windows

package hostdesktop

func newHostDesktopAccessibilityDriver() hostDesktopAccessibilityDriver {
	return unsupportedDesktopAccessibility{}
}
