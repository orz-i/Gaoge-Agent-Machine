package app

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestProfileValidationAndRedaction(t *testing.T) {
	profile, err := NewProfile("本地开发", "http://127.0.0.1:48123", "tok_en-1.abc")
	if err != nil {
		t.Fatal(err)
	}
	if profile.Info().Kind != LocalEndpoint {
		t.Fatalf("endpoint kind = %q, want local", profile.Info().Kind)
	}
	if got := profile.String(); strings.Contains(got, "tok_en-1.abc") || !strings.Contains(got, "REDACTED") {
		t.Fatalf("profile string exposed secret: %q", got)
	}
	b, err := json.Marshal(profile)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "tok_en-1.abc") || strings.Contains(string(b), "token") {
		t.Fatalf("profile JSON exposed secret: %s", b)
	}
	for _, test := range []struct {
		name, endpoint, token string
	}{
		{"bad scheme", "http://example.com", "token"},
		{"bad token", "https://example.com", "tok en"},
		{"bearer prefix", "https://example.com", "Bearer token"},
		{"userinfo", "https://user@example.com", "token"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := NewProfile("test", test.endpoint, test.token); err == nil {
				t.Fatal("NewProfile accepted invalid profile")
			}
		})
	}
}
