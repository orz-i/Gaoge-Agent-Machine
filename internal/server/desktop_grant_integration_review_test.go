package server

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

// A signed claim can be valid at admission but lose its grant while the
// worker confirms STOP. Neither owner may resume on a later policy renewal.
func TestManagedGrantExpiresDuringDesktopHandoff(t *testing.T) {
	f := newStrictGuest(t).f
	expired := desktopJSON(t, map[string]any{
		"version":           1,
		"operatorPublicKey": base64.StdEncoding.EncodeToString(f.key[ed25519.SeedSize:]),
		"managed": []any{map[string]any{
			"machineId": privateMachine, "runtime": "docker", "imageId": privateImage, "workerVersion": privateWorker,
			"expiresAt": time.Now().Add(-time.Minute).UTC().Format(time.RFC3339), "accepted": desktopRequirement("isolated").Require,
		}},
	})
	expire := sync.OnceValue(func() error { return platform.WritePrivateFile(f.file, expired) })
	f.driver.bindingFailure = func(machine.StrictDesktopTarget) error {
		if f.driver.stopped.Load() != 0 {
			return expire()
		}
		return nil
	}
	ctx := t.Context()
	h, info := f.open(t, "isolated")
	shot, err := h.Screenshot(ctx, info.Control.Token)
	if err != nil {
		t.Fatal(err)
	}
	req := v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: info.ControlEpoch}
	sig, err := client.SignDesktopControl(f.key, info.MachineID, info.ID, req.Owner, req.ExpectedEpoch)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := h.Control(ctx, req, sig)
	var api *client.APIError
	if grant.Token != "" || !errors.Is(err, client.ErrDesktopOutcomeUnknown) || !errors.As(err, &api) || api.Status != http.StatusServiceUnavailable || api.Detail.Retry == nil || *api.Detail.Retry {
		t.Fatalf("handoff after expiry returned a token or an incorrect receipt: %v", err)
	}
	waitDesktop(t, f.driver.closed)
	policy, err := f.desktopPolicy.Read(f.allowHostDesktop)
	if err != nil || policy.MayDiscover(info.MachineID) {
		t.Fatalf("expected a valid but expired policy: %v", err)
	}
	f.authorize(t, "isolated")
	path := "/v1/machines/" + info.MachineID + "/desktops/" + info.ID + "/actions"
	action := desktopType(info.Control.Token, info.ControlEpoch, shot.ObservationID)
	checkDesktopNonDelivery(t, f.request("POST", path, desktopJSON(t, action), nil), http.StatusNotFound, "not_found")
	if f.driver.sent.Load() != 0 || f.driver.stopped.Load() != 1 || f.driver.closes.Load() != 1 {
		t.Fatal("expired handoff dispatched input or repeated cleanup")
	}
}
