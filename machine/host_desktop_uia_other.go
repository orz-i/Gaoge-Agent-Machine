//go:build !windows

package machine

func newHostDesktopAccessibilityDriver() hostDesktopAccessibilityDriver {
	return unsupportedDesktopAccessibility{}
}
