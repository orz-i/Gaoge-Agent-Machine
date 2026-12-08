package machine

import (
	"context"
	"errors"
	"testing"
)

func TestBrowserControlOwnerGuardsAgentAndManualInput(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	browser := &Browser{ctx: ctx, gate: make(chan struct{}, 1)}
	browser.gate <- struct{}{}
	if got := browser.ControlOwner(); got != "agent" {
		t.Fatalf("default owner = %q, want agent", got)
	}
	if err := browser.SetControlOwner("invalid"); err == nil {
		t.Fatal("invalid owner accepted")
	}
	if err := browser.SetControlOwner("manual"); err != nil {
		t.Fatal(err)
	}
	if got := browser.ControlOwner(); got != "manual" {
		t.Fatalf("owner after takeover = %q, want manual", got)
	}
	for name, action := range map[string]func() error{
		"navigate": func() error { return browser.Navigate(ctx, "https://example.test") },
		"click":    func() error { return browser.Click(ctx, "#button") },
		"fill":     func() error { return browser.Fill(ctx, "#input", "value") },
	} {
		if err := action(); !errors.Is(err, ErrManualControl) {
			t.Errorf("agent %s under takeover = %v, want ErrManualControl", name, err)
		}
	}
	if err := browser.SetControlOwner("agent"); err != nil {
		t.Fatal(err)
	}
	if got := browser.ControlOwner(); got != "agent" {
		t.Fatalf("owner after handback = %q, want agent", got)
	}
	if err := browser.ManualMouse(ctx, "move", 1, 2, "", 0, 0); err == nil {
		t.Fatal("manual mouse input was accepted while agent owns the browser")
	}
	if err := browser.ManualKey(ctx, "down", "Enter", ""); err == nil {
		t.Fatal("manual key input was accepted while agent owns the browser")
	}
}
