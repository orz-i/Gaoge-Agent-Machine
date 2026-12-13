package machine

import (
	"context"

	"github.com/orz-i/Gaoge-Agent-Machine/machine/browser"
)

type (
	Browser     = browser.Browser
	BrowserPage = browser.BrowserPage
)

var (
	ErrManualControl       = browser.ErrManualControl
	ErrObservationRequired = browser.ErrObservationRequired
	ErrNavigationDenied    = browser.ErrNavigationDenied
)

func OpenBrowser(ctx context.Context, executable string) (*Browser, error) {
	return browser.OpenBrowser(ctx, executable)
}

func DiscoverBrowserExecutable() string {
	return browser.DiscoverBrowserExecutable()
}

func ValidateBrowserNavigationURL(ctx context.Context, raw string, allowedOrigins map[string]bool) error {
	return browser.ValidateBrowserNavigationURL(ctx, raw, allowedOrigins)
}
