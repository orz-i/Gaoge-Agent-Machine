package integration

import (
	"context"
	"errors"
	"net/http"
	"os"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// Opt in separately with a real pre-negotiation executable (e.g. a60289a).
// The old server has no policy file support. Give it a new, empty Docker
// scope, a private workspace and only the same preloaded test image.
func TestStrictDesktopLegacyServer(t *testing.T) {
	binary := os.Getenv("GAM_STRICT_DESKTOP_LEGACY_BINARY")
	if binary == "" {
		t.Skip("set GAM_STRICT_DESKTOP_LEGACY_BINARY to an executable built from a60289a")
	}
	image := os.Getenv("GAM_DOCKER_DESKTOP_IMAGE")
	if image == "" {
		t.Fatal("GAM_STRICT_DESKTOP_LEGACY_BINARY requires GAM_DOCKER_DESKTOP_IMAGE")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	f := &strictFixture{ctx: ctx}
	p, token, hub := startDesktopConnect(t, binary, f.dockerArgs(image))
	f.local = p.client
	defer f.remove(t, f.local)
	f.start(t, ctx, f.local, image)
	if !f.Desktop {
		t.Fatal("legacy desktop must be available to test fallback refusal")
	}
	direct := desktopEndpoint{sdk: f.local, url: p.url, token: token}
	for _, ep := range []desktopEndpoint{direct, hub.edge(t, f.ID)} {
		name := "direct"
		if ep.hub != nil {
			name = "reverse"
		}
		if !t.Run(name, func(t *testing.T) {
			req := desktopRequest(tkEditor)
			if h, _, err := ep.sdk.OpenStrictDesktop(ctx, f.ID, req); h != nil || !errors.Is(err, v1.ErrCapabilityUnavailable) {
				t.Fatalf("negotiation with legacy server: %v", err)
			}
			// Even a POST after stale discovery cannot enter legacy creation.
			data, err := v1.EncodeDesktopJSON(req)
			if err != nil {
				t.Fatal(err)
			}
			res := f.post(t, ep, "/strict", data, http.Header{v1.ContentDigestHeader: {v1.DesktopContentDigest(data)}})
			if err := res.Body.Close(); err != nil {
				t.Fatal(err)
			}
			if res.StatusCode != http.StatusMethodNotAllowed {
				t.Fatalf("expected the a60289a route table to reject POST /strict, got %d", res.StatusCode)
			}
			list, err := f.local.ListDesktops(ctx, f.ID)
			if err != nil || len(list) != 0 {
				t.Fatalf("strict request created a legacy session: %v", err)
			}
			f.reclaimed(t)
			old, err := ep.sdk.OpenDesktop(ctx, f.ID, v1.DesktopCreate{Width: 800, Height: 600})
			if err != nil || old.Control.Token == "" || old.Bound != nil {
				t.Fatalf("explicit legacy creation: %v", err)
			}
			d, err := ep.sdk.DiscoverDesktops(ctx, f.ID)
			if err != nil || len(d.Capabilities) != 0 || len(d.Desktops) != 1 || d.Desktops[0].ID != old.ID || d.Desktops[0].Control.Token != "" {
				t.Fatalf("SDK did not redact legacy discovery or reported capabilities: %v", err)
			}
			if err := ep.sdk.CloseDesktop(ctx, f.ID, old.ID); err != nil {
				t.Fatal(err)
			}
			f.reclaimed(t)
		}) {
			return
		}
	}
}
