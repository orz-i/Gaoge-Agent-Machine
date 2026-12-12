package machine

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
)

var ErrNavigationDenied = errors.New("browser navigation is outside the configured URL policy")

type browserDNSResolver interface {
	LookupIPAddr(context.Context, string) ([]net.IPAddr, error)
}

// ValidateBrowserNavigationURL validates explicitly requested navigation, not
// redirects or subresources. Explicit origins retain their exact allowlist
// semantics; the default permits public addresses and literal loopback targets.
func ValidateBrowserNavigationURL(ctx context.Context, raw string, allowedOrigins map[string]bool) error {
	return validateBrowserNavigationURL(ctx, raw, allowedOrigins, net.DefaultResolver)
}

// Passing the resolver explicitly keeps DNS tests deterministic without a
// mutable package-global hook or races between simultaneous requests.
func validateBrowserNavigationURL(ctx context.Context, raw string, allowedOrigins map[string]bool, resolver browserDNSResolver) error {
	if raw == "about:blank" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("%w: HTTP(S) URL without credentials required", ErrNavigationDenied)
	}
	if len(allowedOrigins) > 0 {
		if !allowedOrigins[strings.ToLower(u.Scheme+"://"+u.Host)] {
			return ErrNavigationDenied
		}
		return nil
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil {
		if ip.IsLoopback() || !blockedBrowserIP(ip) {
			return nil
		}
		return ErrNavigationDenied
	}
	return validateBrowserDNS(ctx, host, resolver)
}

func validateBrowserDNS(ctx context.Context, host string, resolver browserDNSResolver) error {
	lookupCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	addresses, err := resolver.LookupIPAddr(lookupCtx, host)
	if err != nil {
		return fmt.Errorf("%w: resolve browser hostname: %w", ErrNavigationDenied, err)
	}
	if len(addresses) == 0 {
		return fmt.Errorf("%w: browser hostname has no addresses", ErrNavigationDenied)
	}
	for _, address := range addresses {
		if blockedBrowserIP(address.IP) || address.IP.IsLoopback() {
			return ErrNavigationDenied
		}
	}
	return nil
}

func blockedBrowserIP(ip net.IP) bool {
	if ip == nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
		return true
	}
	// Carrier-grade NAT (100.64.0.0/10) is not covered by net.IP.IsPrivate.
	v4 := ip.To4()
	return v4 != nil && v4[0] == 100 && v4[1]&0xc0 == 64
}
