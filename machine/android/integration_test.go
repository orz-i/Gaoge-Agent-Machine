package android

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/mobile"
)

func TestAndroidIntegration(t *testing.T) {
	serial := os.Getenv("GAM_ANDROID_SERIAL")
	jar := os.Getenv("GAM_ANDROID_AGENT_JAR")
	if serial == "" || jar == "" {
		t.Skip("set GAM_ANDROID_SERIAL and GAM_ANDROID_AGENT_JAR to run Android integration test")
	}

	backend, err := Open(Options{AgentJAR: jar})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() {
		if closeErr := backend.Close(); closeErr != nil {
			t.Errorf("backend.Close: %v", closeErr)
		}
	}()

	devices, err := backend.ListDevices(t.Context())
	if err != nil {
		t.Fatalf("ListDevices: %v", err)
	}
	var dev DeviceInfo
	found := false
	for _, item := range devices {
		if item.Serial == serial {
			dev = item
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("device %q not found in %+v", serial, devices)
	}

	offers, target, _, err := backend.Discover(t.Context(), dev.ID, DiscoverOptions{})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if err := offers.Validate(); err != nil {
		t.Fatalf("offers.Validate: %v", err)
	}

	opts := mobile.Options{
		Info: v1.ComputerSession{
			ID:        "mob-it-1",
			MachineID: dev.ID,
			Kind:      "mobile",
			ExpiresAt: time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339Nano),
		},
		Request: v1.MobileStrictCreate{
			DisplayID: "0",
			Require:   readOnlyProfile(v1.MobilePrivilegeADBShell),
		},
		Discovery:   offers,
		Reauthorize: func(context.Context) error { return nil },
	}
	sess, created, err := backend.StartStrictSession(t.Context(), opts, dev, target)
	if err != nil {
		t.Fatalf("StartStrictSession: %v", err)
	}
	defer func() {
		if closeErr := sess.Close(); closeErr != nil {
			t.Errorf("sess.Close: %v", closeErr)
		}
	}()
	if created.ID != "mob-it-1" || created.Width <= 0 || created.Height <= 0 {
		t.Fatalf("unexpected created session: %+v", created)
	}

	shot, err := sess.Screenshot(t.Context(), "", v1.DesktopScreenshotOptions{})
	if err != nil && !errors.Is(err, mobile.ErrSecureWindowBlocked) && !errors.Is(err, mobile.ErrLocked) {
		t.Fatalf("Screenshot: %v", err)
	}
	if err == nil && len(shot.PNG) == 0 {
		t.Fatal("Screenshot returned empty PNG")
	}

	snap, err := sess.Snapshot(t.Context(), "", v1.DesktopElementQuery{})
	if err != nil && !errors.Is(err, mobile.ErrSecureWindowBlocked) && !errors.Is(err, mobile.ErrLocked) {
		t.Fatalf("Snapshot: %v", err)
	}
	if err == nil && snap.DisplayID != "0" {
		t.Fatalf("unexpected snapshot displayId: %q", snap.DisplayID)
	}
}
