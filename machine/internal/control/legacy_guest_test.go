package control_test

import (
	"context"
	"errors"
	"testing"

	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/control"
)

func TestGuestTokenDoesNotRelaxNegotiatedProofs(t *testing.T) {
	ctx := t.Context()
	d := newDesktop(t, true, nil)
	proof := d.observe(t, d.agent)
	if d.LegacyGuestGrant() != (control.Grant{}) {
		t.Fatal("legacy listing exposed negotiated credentials")
	}
	if _, err := d.TransferLegacyGuest(ctx, "agent"); !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("unsigned claim changed negotiated control: %v", err)
	}
	if err := d.ApplyLegacyGuest(ctx, proof.Token, failRun(t)); !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("negotiated token passed without observation: %v", err)
	}
	d.state(t, "agent", 1, false)
	gate := make(chan struct{}, 1)
	gate <- struct{}{}
	var guest control.Lease
	if err := guest.InitLegacyGuest(ctx, gate, func(context.Context) error { return nil }, "token"); err != nil {
		t.Fatal(err)
	}
	if _, err := guest.TransferStrict(ctx, manual(1)); !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("signed claim changed legacy control: %v", err)
	}
	if _, err := guest.Observe(ctx, "token", d.binding, func(context.Context) error { return nil }); !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("legacy token produced a negotiated observation: %v", err)
	}
	if err := guest.PhysicalTakeover(ctx); !errors.Is(err, control.ErrControlDenied) {
		t.Fatalf("legacy guest allowed physical takeover: %v", err)
	}
}
