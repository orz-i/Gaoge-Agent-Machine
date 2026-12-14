package client

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/desktopauth"
)

const (
	strictRoot     = "/v1/machines/m/desktops"
	strictList     = "GET " + strictRoot + "?include=capabilities"
	strictOpen     = "POST " + strictRoot + "/strict"
	strictShot     = "GET " + strictRoot + "/s/screenshot"
	strictSnapshot = "GET " + strictRoot + "/s/snapshot"
	strictAction   = "POST " + strictRoot + "/s/actions"
	strictControl  = "POST " + strictRoot + "/s/control"
	strictClose    = "DELETE " + strictRoot + "/s"
)

func strictRequest(policy string) v1.DesktopStrictCreate {
	p := v1.DesktopProfile{Target: "interactive", InputPolicy: policy, Observations: []string{"windows", "tree"}, Actions: []v1.DesktopActionSpec{}}
	switch policy {
	case "isolated":
		p.Target, p.AppID = "managed", "gam.fixture.editor"
		p.Observations = []string{"screenshot"}
		p.Actions = []v1.DesktopActionSpec{{Kind: "click", CoordSpace: "frame", Button: "left"}, {Kind: "type"}}
		return v1.DesktopStrictCreate{Width: 320, Height: 200, Require: p}
	case "shared":
		p.Observations = []string{"screenshot"}
		p.Actions = []v1.DesktopActionSpec{{Kind: "key", Key: "enter"}}
	case "targeted":
		p.Actions = []v1.DesktopActionSpec{{Kind: "invoke", Mode: "accessibility"}, {Kind: "set_value", Mode: "accessibility"}}
	}
	return v1.DesktopStrictCreate{DisplayID: "d", Require: p}
}

func strictOffer(req v1.DesktopStrictCreate) v1.DesktopDiscovery {
	d := v1.DesktopDiscovery{Desktops: []v1.DesktopSession{}, Capabilities: []v1.DesktopProfile{req.Require}}
	if req.DisplayID != "" {
		d.Displays = []v1.DesktopDisplay{{ID: "d", X: -320, Width: 320, Height: 200, ScaleFactor: 1.5}}
	}
	return d
}

func strictSession(req v1.DesktopStrictCreate) v1.DesktopSession {
	s := v1.DesktopSession{
		ComputerSession: v1.ComputerSession{MachineID: "m", Kind: "desktop", ID: "s", ExpiresAt: time.Now().Add(20 * time.Minute).UTC().Format(time.RFC3339)},
		Bound:           &req.Require, DisplayID: "d", Width: 320, Height: 200,
	}
	if req.Require.InputPolicy == "read_only" {
		s.Control.Mode = "read_only"
	} else {
		s.Control = v1.DesktopControl{Mode: "agent", Token: "t1"}
		s.ControlOwner, s.ControlEpoch, s.ObservationNeeded = "agent", 1, true
	}
	return s
}

func strictReceipt(owner string, epoch uint64) v1.DesktopActionResult {
	return v1.DesktopActionResult{
		OK: true, Method: "input", ControlOwner: owner, ControlEpoch: epoch, ObservationNeeded: true,
		Delivery: "unverified", Retry: new(false), DisplayID: "d", Width: 320, Height: 200,
	}
}

func strictTransfer(owner, token string, epoch uint64) v1.DesktopControlResult {
	return v1.DesktopControlResult{ID: "s", Mode: owner, Token: token, ControlOwner: owner, ControlEpoch: epoch, ObservationNeeded: true}
}

func strictClick() v1.DesktopStrictAction {
	return v1.DesktopStrictAction{Kind: "click", CoordSpace: "frame", Button: "left", X: new(0), Y: new(0), ControlToken: "t1", ExpectedEpoch: 1, ObservationID: "o1"}
}

func strictPNG(t *testing.T, width int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, width, 200))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func wireJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type desktopStep struct {
	route, token string
	body         any
	authorize    ed25519.PublicKey
	status       int
	reply        any
	modify       func(*http.Response)
	failure      error
}

func frameStep(t *testing.T, token, id string) desktopStep {
	t.Helper()
	return desktopStep{route: strictShot, token: token, reply: string(strictPNG(t, 320)), modify: func(r *http.Response) {
		r.Header.Set("Content-Type", "image/png")
		r.Header.Set(v1.DesktopDisplayIDHeader, "d")
		if id != "" {
			r.Header.Set(v1.DesktopObservationIDHeader, id)
		}
	}}
}

func desktopScript(t *testing.T, steps ...desktopStep) *Client {
	t.Helper()
	index := 0
	t.Cleanup(func() {
		if index != len(steps) {
			t.Errorf("dispatched %d requests, want exactly %d", index, len(steps))
		}
	})
	transport := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
		route := r.Method + " " + r.URL.RequestURI()
		index++
		if index > len(steps) || steps[index-1].route != route {
			t.Fatalf("unexpected request #%d: %s", index, route)
		}
		step := steps[index-1]
		step.checkRequest(t, r)
		if step.failure != nil {
			return nil, step.failure
		}
		return step.response(t), nil
	})
	return &Client{base: "http://127.0.0.1", token: "bearer", http: &http.Client{Transport: transport}}
}

func (step desktopStep) checkRequest(t *testing.T, r *http.Request) {
	t.Helper()
	if r.GetBody != nil || r.Header.Get("Idempotency-Key") != "" || !slices.Equal(r.Header.Values("Authorization"), []string{"Bearer bearer"}) {
		t.Fatalf("replayable or unauthenticated request %s", step.route)
	}
	var token []string
	if step.token != "" {
		token = []string{step.token}
	}
	if !slices.Equal(r.Header.Values(v1.DesktopControlTokenHeader), token) {
		t.Fatalf("unexpected observation token on %s", step.route)
	}
	var body []byte
	if r.Body != nil {
		var err error
		body, err = io.ReadAll(r.Body)
		if err = errors.Join(err, r.Body.Close()); err != nil {
			t.Fatal(err)
		}
	}
	if step.body != nil {
		if r.Header.Get("Content-Type") != "application/json" || string(body) != wireJSON(t, step.body) {
			t.Fatalf("wrong %s request body %s", step.route, body)
		}
	} else if len(body) != 0 {
		t.Fatalf("unexpected body on %s", step.route)
	}
	if digests := r.Header.Values("Content-Digest"); step.route == strictOpen {
		sum := sha256.Sum256(body)
		if !slices.Equal(digests, []string{"sha-256=:" + base64.StdEncoding.EncodeToString(sum[:]) + ":"}) {
			t.Fatalf("wrong digest for original body %s", body)
		}
	} else if len(digests) != 0 {
		t.Fatal("unexpected Content-Digest")
	}
	values := r.Header.Values("X-Desktop-Control-Authorization")
	if req, ok := step.body.(v1.DesktopStrictControl); ok {
		if err := desktopauth.VerifyControl(step.authorize, "m", "s", req.Owner, req.ExpectedEpoch, values); err != nil {
			t.Fatal(err)
		}
	} else if len(values) != 0 {
		t.Fatal("operator authorization leaked to non-control request")
	}
}

func (step desktopStep) response(t *testing.T) *http.Response {
	t.Helper()
	status := step.status
	if status == 0 {
		status = http.StatusOK
	}
	text, ok := step.reply.(string)
	if !ok && step.reply != nil {
		text = wireJSON(t, step.reply)
	}
	response := &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(text))}
	if step.modify != nil {
		step.modify(response)
	}
	return response
}

func openScript(t *testing.T, req v1.DesktopStrictCreate, steps ...desktopStep) (*StrictDesktop, v1.DesktopSession) {
	t.Helper()
	c := desktopScript(t, append([]desktopStep{
		{route: strictList, reply: strictOffer(req)},
		{route: strictOpen, body: req, status: 201, reply: strictSession(req)},
	}, steps...)...)
	h, s, err := c.OpenStrictDesktop(t.Context(), "m", req)
	if err != nil {
		t.Fatal(err)
	}
	return h, s
}

func desktopOperator(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, key
}

func transferWithKey(ctx context.Context, h *StrictDesktop, key ed25519.PrivateKey, req v1.DesktopStrictControl) (v1.DesktopControlResult, error) {
	sig, err := SignDesktopControl(key, "m", "s", req.Owner, req.ExpectedEpoch)
	if err != nil {
		return v1.DesktopControlResult{}, err
	}
	return h.Control(ctx, req, sig)
}

func TestStrictDesktopWireLifecycle(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pub, key := desktopOperator(t)
	click := strictClick()
	manual := v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1}
	reclaim := v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 2}
	handback := v1.DesktopStrictControl{Owner: "agent", ExpectedEpoch: 3, ControlToken: "t3"}
	text := v1.DesktopStrictAction{Kind: "type", Text: new(""), ControlToken: "t2", ObservationID: "o2", ExpectedEpoch: 2}
	h, s := openScript(t, strictRequest("isolated"),
		frameStep(t, "t1", "o1"),
		desktopStep{route: strictAction, body: click, reply: strictReceipt("agent", 1)},
		desktopStep{route: strictControl, body: manual, authorize: pub, reply: strictTransfer("manual", "t2", 2)},
		frameStep(t, "t2", "o2"),
		desktopStep{route: strictAction, body: text, reply: strictReceipt("manual", 2)},
		desktopStep{route: strictControl, body: reclaim, authorize: pub, reply: strictTransfer("manual", "t3", 3)},
		desktopStep{route: strictControl, body: handback, authorize: pub, reply: strictTransfer("agent", "t4", 4)},
		frameStep(t, "t4", "o4"),
		desktopStep{route: strictClose, status: 204},
	)
	if s.Control.Token != "t1" || s.Bound.AppID != "gam.fixture.editor" || s.ControlEpoch != 1 {
		t.Fatalf("unexpected created desktop %+v", s)
	}
	s.Bound.Actions[0].Button = "right"
	if _, err := h.Screenshot(ctx, ""); err == nil {
		t.Fatal("missing lease accepted")
	}
	shot, err := h.Screenshot(ctx, s.Control.Token)
	if err != nil || shot.ObservationID != "o1" || shot.DisplayID != "d" || shot.Width != 320 || shot.Height != 200 {
		t.Fatalf("frame: %s %v", shot.ObservationID, err)
	}
	for _, mutate := range []func(*v1.DesktopStrictAction){
		func(a *v1.DesktopStrictAction) { a.Button = "right" },
		func(a *v1.DesktopStrictAction) { a.X = nil },
		func(a *v1.DesktopStrictAction) { a.Y = new(200) },
		func(a *v1.DesktopStrictAction) { a.ControlToken = "bad" },
		func(a *v1.DesktopStrictAction) { a.ObservationID = "o0" },
		func(a *v1.DesktopStrictAction) { a.ExpectedEpoch++ },
	} {
		bad := click
		mutate(&bad)
		if _, err := h.Action(ctx, bad); err == nil {
			t.Fatal("invalid click sent")
		}
	}
	if got, err := h.Action(ctx, click); err != nil || !reflect.DeepEqual(got, strictReceipt("agent", 1)) {
		t.Fatalf("agent action: %+v, %v", got, err)
	}
	if _, err := h.Action(ctx, click); err == nil {
		t.Fatal("observation reused")
	}
	for _, bad := range []string{"", "t1", "bad\r\nheader"} {
		if _, err := h.Control(ctx, manual, bad); err == nil {
			t.Fatal("missing or invalid operator authorization accepted")
		}
	}
	m, err := transferWithKey(ctx, h, key, manual)
	if err != nil || m.Token != "t2" {
		t.Fatalf("takeover: %+v, %v", m, err)
	}
	if _, err := h.Screenshot(ctx, "t1"); err == nil {
		t.Fatal("old writer observed")
	}
	if _, err := h.Action(ctx, text); err == nil {
		t.Fatal("manual input without observation")
	}
	if _, err := h.Screenshot(ctx, m.Token); err != nil {
		t.Fatal(err)
	}
	if got, err := h.Action(ctx, text); err != nil || got.ControlOwner != "manual" {
		t.Fatalf("manual input: %+v %v", got, err)
	}
	if got, err := transferWithKey(ctx, h, key, reclaim); err != nil || got.Token != "t3" {
		t.Fatalf("reclaim: %+v %v", got, err)
	}
	for _, bad := range []v1.DesktopStrictControl{manual, {Owner: "agent", ExpectedEpoch: 3}, {Owner: "agent", ExpectedEpoch: 3, ControlToken: "t2"}} {
		if _, err := transferWithKey(ctx, h, key, bad); err == nil {
			t.Fatal("stale epoch or missing manual token accepted")
		}
	}
	a, err := transferWithKey(ctx, h, key, handback)
	if err != nil || a.Token != "t4" {
		t.Fatalf("return: %+v %v", a, err)
	}
	if _, err := h.Screenshot(ctx, a.Token); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Screenshot(ctx, a.Token); err == nil || h.Close(ctx) == nil {
		t.Fatal("closed session reused")
	}
}
