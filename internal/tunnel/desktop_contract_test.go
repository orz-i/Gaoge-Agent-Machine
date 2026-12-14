package tunnel_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/desktopauth"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/tunnel"
)

func desktopJSON(t *testing.T, status int, value any) desktopReply {
	t.Helper()
	return func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		if value == nil {
			w.WriteHeader(status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if err := json.NewEncoder(w).Encode(value); err != nil {
			t.Error(err)
		}
	}
}

func desktopPNG(t *testing.T) []byte {
	t.Helper()
	var data bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.NoCompression}
	if err := encoder.Encode(&data, image.NewRGBA(image.Rect(0, 0, 320, 200))); err != nil {
		t.Fatal(err)
	}
	if data.Len() <= tunnel.MaxChunkBytes {
		t.Fatal("fixture must span multiple tunnel frames")
	}
	return data.Bytes()
}

func frameStep(t *testing.T, token, observation string, data []byte) desktopStep {
	t.Helper()
	return desktopStep{route: desktopShot, token: token, reply: func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set(v1.DesktopDisplayIDHeader, "display:1")
		w.Header().Set(v1.DesktopWidthHeader, "320")
		w.Header().Set(v1.DesktopHeightHeader, "200")
		w.Header().Set(v1.DesktopDisplayWidthHeader, "320")
		w.Header().Set(v1.DesktopDisplayHeightHeader, "200")
		w.Header().Set(v1.DesktopScaleFactorHeader, "1.5")
		if observation != "" {
			w.Header().Set(v1.DesktopObservationIDHeader, observation)
		}
		if _, err := w.Write(data); err != nil {
			t.Error(err)
		}
	}}
}

func managedRequest() v1.DesktopStrictCreate {
	return v1.DesktopStrictCreate{Width: 320, Height: 200, Require: v1.DesktopProfile{
		Target: "managed", InputPolicy: "isolated", AppID: "gam.fixture.editor", Observations: []string{"screenshot"},
		Actions: []v1.DesktopActionSpec{{Kind: "type"}, {Kind: "key", Key: "enter"}},
	}}
}

func desktopOffer(req v1.DesktopStrictCreate) v1.DesktopDiscovery {
	d := v1.DesktopDiscovery{Desktops: []v1.DesktopSession{}, Capabilities: []v1.DesktopProfile{req.Require}}
	if req.DisplayID != "" {
		d.Displays = []v1.DesktopDisplay{{ID: req.DisplayID, Width: 320, Height: 200, ScaleFactor: 1.5}}
	}
	return d
}

func desktopSession(req v1.DesktopStrictCreate) v1.DesktopSession {
	s := v1.DesktopSession{
		ComputerSession: v1.ComputerSession{ID: "s", MachineID: "local", Kind: "desktop", ExpiresAt: time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339)},
		DisplayID:       "display:1", Width: 320, Height: 200, Bound: &req.Require,
	}
	if req.Require.InputPolicy == "read_only" {
		s.Control.Mode = "read_only"
	} else {
		s.Control = v1.DesktopControl{Mode: "agent", Token: "t1+/="}
		s.ControlOwner, s.ControlEpoch, s.ObservationNeeded = "agent", 1, true
	}
	return s
}

func openDesktopLink(t *testing.T, reverse bool, req v1.DesktopStrictCreate, steps ...desktopStep) (*desktopLink, *client.StrictDesktop, v1.DesktopSession) {
	t.Helper()
	d := newDesktopLink(t, reverse, append([]desktopStep{
		{route: desktopDiscover, reply: desktopJSON(t, 200, desktopOffer(req))},
		{route: desktopCreate, body: req, reply: desktopJSON(t, 201, desktopSession(req))},
	}, steps...)...)
	h, s, err := d.sdk.OpenStrictDesktop(d.ctx, "local", req)
	if err != nil {
		t.Fatal(err)
	}
	return d, h, s
}

func desktopSignature(t *testing.T, key ed25519.PrivateKey, req v1.DesktopStrictControl) string {
	t.Helper()
	sig, err := client.SignDesktopControl(key, "local", "s", req.Owner, req.ExpectedEpoch)
	if err != nil {
		t.Fatal(err)
	}
	return sig
}

func TestDesktopSDKTransport(t *testing.T) {
	t.Parallel()
	data := desktopPNG(t)
	operator, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	manual := v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1}
	agent := v1.DesktopStrictControl{Owner: "agent", ExpectedEpoch: 2, ControlToken: "t2"}
	take, give := desktopSignature(t, key, manual), desktopSignature(t, key, agent)
	action := v1.DesktopStrictAction{Kind: "type", Text: new("一次 <&>\n"), ExpectedEpoch: 2, ControlToken: "t2", ObservationID: "o2+/="}
	desktopPaths(t, func(t *testing.T, reverse bool) {
		var transfers atomic.Int32
		transfer := func(w http.ResponseWriter, r *http.Request, body []byte) {
			var req v1.DesktopStrictControl
			if v1.DecodeDesktopJSON(body, &req) != nil || desktopauth.VerifyControl(operator, "local", "s", req.Owner, req.ExpectedEpoch, r.Header.Values(desktopauth.AuthorizationHeader)) != nil {
				desktopJSON(t, 403, v1.Error{Code: "denied", Message: "invalid signature"})(w, r, body)
				return
			}
			transfers.Add(1)
			result := v1.DesktopControlResult{ID: "s", Mode: req.Owner, ControlOwner: req.Owner, ControlEpoch: req.ExpectedEpoch + 1, ObservationNeeded: true, Token: "t2"}
			if req.Owner == "agent" {
				result.Token = "t3"
			}
			desktopJSON(t, 200, result)(w, r, body)
		}
		d, h, s := openDesktopLink(t, reverse, managedRequest(),
			frameStep(t, "t1+/=", "o1", data),
			desktopStep{route: desktopTransfer, body: manual, signature: give, reply: transfer},
			desktopStep{route: desktopTransfer, body: manual, signature: take, reply: transfer},
			frameStep(t, "t2", "o2+/=", data),
			desktopStep{route: desktopAction, body: action, reply: desktopJSON(t, 200, v1.DesktopActionResult{
				OK: true, Method: "input", Delivery: "unverified", Retry: new(false), ControlOwner: "manual", ControlEpoch: 2,
				DisplayID: "display:1", Width: 320, Height: 200, ObservationNeeded: true,
			})},
			desktopStep{route: desktopTransfer, body: agent, signature: give, reply: transfer},
			desktopStep{route: desktopClose, reply: desktopJSON(t, 204, nil)},
		)
		shot, err := h.Screenshot(d.ctx, s.Control.Token)
		if err != nil || !bytes.Equal(shot.PNG, data) || shot.ObservationID != "o1" || shot.DisplayID != s.DisplayID || shot.DisplayWidth != 320 || shot.DisplayHeight != 200 || shot.ScaleFactor != 1.5 {
			t.Fatalf("agent frame or metadata changed: %v", err)
		}
		var api *client.APIError
		if _, err := h.Control(d.ctx, manual, give); !errors.As(err, &api) || api.Status != 403 || api.Detail.Code != "denied" {
			t.Fatalf("wrong authorization accepted: %v", err)
		}
		grant, err := h.Control(d.ctx, manual, take)
		if err != nil || grant.Token != "t2" || grant.ControlEpoch != 2 {
			t.Fatalf("takeover: %v", err)
		}
		shot, err = h.Screenshot(d.ctx, grant.Token)
		if err != nil || !bytes.Equal(shot.PNG, data) || shot.ObservationID != action.ObservationID {
			t.Fatalf("manual observation: %v", err)
		}
		result, err := h.Action(d.ctx, action)
		if err != nil || !result.OK || result.Delivery != "unverified" || result.Retry == nil || *result.Retry {
			t.Fatalf("action: %+v %v", result, err)
		}
		if grant, err = h.Control(d.ctx, agent, give); err != nil || grant.Token != "t3" || grant.ControlEpoch != 3 || transfers.Load() != 2 {
			t.Fatalf("handback after %d transfers: %v", transfers.Load(), err)
		}
		if err := h.Close(d.ctx); err != nil {
			t.Fatal(err)
		}
	})
}

func TestDesktopSDKLegacyTransport(t *testing.T) {
	t.Parallel()
	open := v1.DesktopCreate{Width: 800, Height: 600}
	legacy := desktopSession(managedRequest())
	legacy.Bound, legacy.Width, legacy.Height = nil, open.Width, open.Height
	mode := map[string]string{"mode": "manual"}
	manual := v1.DesktopControl{Mode: "manual", Token: "legacy-token"}
	action := v1.DesktopAction{ControlToken: manual.Token, Kind: "type", Text: "兼容"}
	desktopPaths(t, func(t *testing.T, reverse bool) {
		d := newDesktopLink(t, reverse,
			desktopStep{route: "POST " + desktopRoot, body: open, reply: desktopJSON(t, 201, legacy)},
			desktopStep{route: desktopTransfer, body: mode, reply: desktopJSON(t, 200, manual)},
			desktopStep{route: desktopAction, body: action, reply: desktopJSON(t, 204, nil)},
			desktopStep{route: desktopClose, reply: desktopJSON(t, 204, nil)},
		)
		s, err := d.sdk.OpenDesktop(d.ctx, "local", open)
		if err != nil || s.ID != legacy.ID || s.Bound != nil {
			t.Fatalf("legacy create: %v", err)
		}
		grant, err := d.sdk.TransferDesktopControl(d.ctx, "local", s.ID, manual.Mode)
		if err != nil || grant != manual {
			t.Fatalf("legacy grant: %v", err)
		}
		if err := d.sdk.DesktopAction(d.ctx, "local", s.ID, action); err != nil {
			t.Fatal(err)
		}
		if err := d.sdk.CloseDesktop(d.ctx, "local", s.ID); err != nil {
			t.Fatal(err)
		}
	})
}

func TestDesktopSDKLegacyHostReceipt(t *testing.T) {
	t.Parallel()
	host := v1.DesktopAction{Kind: "type", Text: "旧宿主"}
	ack := v1.DesktopActionResult{OK: true, Method: "input", ControlOwner: "agent", ControlEpoch: 1, DisplayID: "display:1", Width: 800, Height: 600}
	desktopPaths(t, func(t *testing.T, reverse bool) {
		d := newDesktopLink(t, reverse, desktopStep{route: desktopAction, body: host, reply: desktopJSON(t, 200, ack)})
		if result, err := d.sdk.DesktopActionResult(d.ctx, "local", "s", host); err != nil || result != ack {
			t.Fatalf("legacy host receipt: %+v %v", result, err)
		}
	})
}

func TestDesktopSDKSnapshotQuery(t *testing.T) {
	t.Parallel()
	const snapshot = "GET " + desktopRoot + "/s/snapshot"
	const tree = snapshot + "?includeTree=true&name=%E7%AA%97+%23%26&windowId=w%3A%2F%2B%3F%3D"
	req := v1.DesktopStrictCreate{DisplayID: "display:1", Require: v1.DesktopProfile{
		Target: "interactive", InputPolicy: "read_only", Observations: []string{"windows", "tree"}, Actions: []v1.DesktopActionSpec{},
	}}
	list := v1.DesktopSnapshot{DisplayID: req.DisplayID, Width: 320, Height: 200, Displays: desktopOffer(req).Displays, Windows: []v1.DesktopWindow{{ID: "w:/+?=", PID: 11}}}
	desktopPaths(t, func(t *testing.T, reverse bool) {
		d, h, s := openDesktopLink(t, reverse, req,
			desktopStep{route: snapshot, reply: desktopJSON(t, 200, list)},
			desktopStep{route: tree, reply: desktopJSON(t, 409, v1.Error{Code: "element_stale", Message: "closed"})},
		)
		got, err := h.Snapshot(d.ctx, "", v1.DesktopElementQuery{})
		if err != nil || len(got.Windows) != 1 || s.Control.Token != "" {
			t.Fatalf("read-only windows: %v", err)
		}
		_, err = h.Snapshot(d.ctx, "", v1.DesktopElementQuery{IncludeTree: true, WindowID: got.Windows[0].ID, Name: "窗 #&"})
		var api *client.APIError
		if !errors.As(err, &api) || api.Status != 409 || api.Detail.Code != v1.CodeElementStale {
			t.Fatalf("lost tree failure: %v", err)
		}
	})
}
