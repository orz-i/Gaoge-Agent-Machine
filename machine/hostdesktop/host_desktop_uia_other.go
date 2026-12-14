//go:build !windows && !darwin

package hostdesktop

func newHostDesktopAccessibilityDriver() hostDesktopAccessibilityDriver {
	return unsupportedDesktopAccessibility{}
}
