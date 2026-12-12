package machine

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"
)

type browserResolverFunc func(context.Context, string) ([]net.IPAddr, error)

func (f browserResolverFunc) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	return f(ctx, host)
}

func TestBrowserNavigationLiteralPolicy(t *testing.T) {
	for _, raw := range []string{"about:blank", "http://localhost:8080/", "https://LOCALHOST/", "http://127.0.0.1/", "http://127.99.8.7/", "http://[::1]:8000/", "https://8.8.8.8/", "https://1.1.1.1/", "https://[2606:4700:4700::1111]/"} {
		t.Run(raw, func(t *testing.T) {
			if err := ValidateBrowserNavigationURL(context.Background(), raw, nil); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, raw := range []string{"", "file:///etc/passwd", "javascript:alert(1)", "ftp://8.8.8.8/", "https:///path", "https://user:password@8.8.8.8/", "http://10.0.0.1", "http://192.168.1.1", "http://172.16.0.1", "http://172.31.255.255", "http://169.254.169.254", "http://0.0.0.0", "http://224.0.0.1", "http://100.64.0.1", "http://100.127.255.255", "http://[fc00::1]", "http://[fd12::1]", "http://[fe80::1]", "http://[ff02::1]", "http://[::]", "http://[::ffff:192.168.1.1]", "http://[::ffff:100.64.0.1]"} {
		t.Run(raw, func(t *testing.T) {
			if err := ValidateBrowserNavigationURL(context.Background(), raw, nil); !errors.Is(err, ErrNavigationDenied) {
				t.Fatalf("expected denied, got %v", err)
			}
		})
	}
}

func TestBrowserNavigationDNSPolicy(t *testing.T) {
	for _, tc := range []struct {
		name string
		ips  []string
		fail bool
	}{
		{"public", []string{"8.8.8.8", "2606:4700:4700::1111"}, false},
		{"loopback rebinding", []string{"8.8.8.8", "127.0.0.1"}, true},
		{"IPv6 loopback rebinding", []string{"::1"}, true},
		{"private rebinding", []string{"8.8.8.8", "10.1.2.3"}, true},
		{"metadata", []string{"169.254.169.254"}, true},
		{"CGNAT", []string{"100.64.1.1"}, true},
		{"empty", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resolver := browserResolverFunc(func(ctx context.Context, host string) ([]net.IPAddr, error) {
				if host != "example.test" {
					t.Fatalf("hostname = %q", host)
				}
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) > 3*time.Second {
					t.Fatal("DNS resolution is not bounded")
				}
				var addresses []net.IPAddr
				for _, ip := range tc.ips {
					addresses = append(addresses, net.IPAddr{IP: net.ParseIP(ip)})
				}
				return addresses, nil
			})
			err := validateBrowserNavigationURL(context.Background(), "https://example.test/page", nil, resolver)
			if tc.fail != errors.Is(err, ErrNavigationDenied) {
				t.Fatalf("policy error = %v, denied=%v", err, tc.fail)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := validateBrowserNavigationURL(ctx, "https://example.test", nil, browserResolverFunc(func(ctx context.Context, _ string) ([]net.IPAddr, error) { return nil, ctx.Err() }))
	if !errors.Is(err, context.Canceled) || !errors.Is(err, ErrNavigationDenied) {
		t.Fatalf("DNS cancellation = %v", err)
	}
	err = validateBrowserNavigationURL(context.Background(), "https://example.test", nil, browserResolverFunc(func(context.Context, string) ([]net.IPAddr, error) { return nil, errors.New("no DNS") }))
	if !errors.Is(err, ErrNavigationDenied) {
		t.Fatal("DNS failure accepted")
	}
}

func TestBrowserNavigationExplicitOrigins(t *testing.T) {
	origins := map[string]bool{"https://allowed.example:443": true, "http://10.0.0.1": true}
	resolver := browserResolverFunc(func(context.Context, string) ([]net.IPAddr, error) {
		t.Fatal("explicit allowlist must not resolve DNS")
		return nil, nil
	})
	for _, raw := range []string{"about:blank", "https://ALLOWED.EXAMPLE:443/path?q=x", "http://10.0.0.1/path"} {
		if err := validateBrowserNavigationURL(context.Background(), raw, origins, resolver); err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
	}
	for _, raw := range []string{"https://allowed.example", "http://allowed.example:443", "https://other.example:443", "http://localhost", "https://user@allowed.example:443"} {
		if err := validateBrowserNavigationURL(context.Background(), raw, origins, resolver); !errors.Is(err, ErrNavigationDenied) {
			t.Fatalf("accepted %s: %v", raw, err)
		}
	}
}
