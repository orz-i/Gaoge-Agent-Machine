package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

func digestHeaders(data []byte) http.Header {
	return http.Header{v1.ContentDigestHeader: {v1.DesktopContentDigest(data)}}
}

func TestStrictDesktopWithoutPolicyIsLegacyOnly(t *testing.T) {
	f := newStrictFixture(t)
	g := f.attachGuest()
	ctx := t.Context()
	for mid, purpose := range map[string]string{"local": "shared", privateMachine: "isolated"} {
		listing, err := f.api.DiscoverDesktops(ctx, mid)
		if err != nil || listing.Capabilities == nil || len(listing.Capabilities)+len(listing.Displays)+len(listing.Desktops) != 0 {
			t.Fatalf("discovery without policy for %s: %+v %v", mid, listing, err)
		}
		req := desktopRequirement(purpose)
		if _, _, err := f.api.OpenStrictDesktop(ctx, mid, req); !errors.Is(err, v1.ErrCapabilityUnavailable) {
			t.Fatalf("SDK opened %s without a policy: %v", mid, err)
		}
		body := desktopJSON(t, req)
		w := f.request("POST", "/v1/machines/"+mid+"/desktops/strict", body, digestHeaders(body))
		checkDesktopNonDelivery(t, w, 409, v1.CodeCapabilityUnavailable)
	}
	if f.legacyChecks.Load()+f.legacyStarts.Load()+f.queries.Load()+f.starts.Load()+g.discovered.Load() != 0 {
		t.Fatal("negotiation without a policy reached a desktop driver")
	}
	info, err := f.api.OpenDesktop(ctx, "local", v1.DesktopCreate{})
	if err != nil || info.Bound != nil || info.Control.Token == "" || f.legacyStarts.Load() != 1 {
		t.Fatalf("legacy startup without a policy: %v", err)
	}
	list, err := f.api.ListDesktops(ctx, "local")
	if err != nil || len(list) != 1 || list[0].ID != info.ID || list[0].Control != info.Control || list[0].Bound != nil {
		t.Fatalf("legacy listing changed: %v", err)
	}
	if err := f.api.CloseDesktop(ctx, "local", info.ID); err != nil {
		t.Fatal(err)
	}
}

func TestStrictDesktopRejectsDowngradesBeforeReadiness(t *testing.T) {
	f := newStrictFixture(t, "shared", "legacy")
	req := desktopRequirement("shared")
	data := desktopJSON(t, req)
	path := localDesktops + "/strict"
	good := string(data)
	for _, body := range []string{
		"", "null", "{}", `{"require":null}`, `{"require":{}}`, good + "{}",
		strings.Replace(good, `"require"`, `"Require"`, 1), strings.Replace(good, `"require"`, `"require":{},"require"`, 1),
		strings.Replace(good, `"actions"`, `"actions":[],"actions"`, 1), strings.Replace(good, `"kind"`, `"kind":"type","kind"`, 1),
		strings.Replace(good, `"kind"`, `"private-key":42,"kind"`, 1), strings.Replace(good, `[{"kind":"type"}]`, "null", 1),
		strings.Replace(good, `[{"kind":"type"}]`, "[]", 1), strings.Replace(good, `"shared"`, `"read_only"`, 1),
	} {
		w := f.request("POST", path, []byte(body), digestHeaders([]byte(body)))
		checkDesktopNonDelivery(t, w, 400, "invalid_request")
	}
	more := req
	more.Require.Actions = append(more.Require.Actions, v1.DesktopActionSpec{Kind: "key", Key: "enter"})
	digest := v1.DesktopContentDigest(data)
	for _, headers := range []http.Header{
		nil, digestHeaders(desktopJSON(t, more)),
		{v1.ContentDigestHeader: {digest, digest}},
		{v1.ContentDigestHeader: {digest + ", " + digest}},
		{v1.ContentDigestHeader: {digest}, v1.DesktopControlTokenHeader: {"private-token"}},
		{v1.ContentDigestHeader: {digest}, "Content-Type": {"application/json", "application/json"}},
		{v1.ContentDigestHeader: {digest}, "Content-Type": {"application/json; charset=utf-16"}},
		{v1.ContentDigestHeader: {digest}, "Content-Encoding": {"gzip"}},
		{v1.ContentDigestHeader: {digest}, "Trailer": {v1.ContentDigestHeader}},
	} {
		checkDesktopNonDelivery(t, f.request("POST", path, data, headers), 400, "invalid_request")
	}
	for _, suffix := range []string{"?control_token=private", "?require=x", "?x=%zz"} {
		checkDesktopNonDelivery(t, f.request("POST", path+suffix, data, digestHeaders(data)), 400, "invalid_request")
	}
	for _, suffix := range []string{"?include=", "?include=capabilities&include=capabilities", "?include=capabilities&foo=1", "?include=other"} {
		desktopRejectionBody(t, f.request("GET", localDesktops+suffix, nil, nil), 400, "invalid_request")
	}
	for _, body := range [][]byte{nil, []byte(`{}`), data} {
		checkDesktopNonDelivery(t, f.request("POST", localDesktops, body, digestHeaders(data)), 400, "invalid_request")
	}
	checkDesktopNonDelivery(t, f.request("POST", localDesktops, data, nil), 400, "invalid_request")
	for _, policy := range []string{"isolated", "targeted", "read_only"} {
		body := desktopJSON(t, desktopRequirement(policy))
		w := f.request("POST", path, body, digestHeaders(body))
		if policy == "isolated" {
			desktopRejectionBody(t, w, 409, v1.CodeCapabilityUnavailable)
		} else {
			desktopRejectionBody(t, w, 403, "denied")
		}
	}
	req.Require.InputPolicy = "isolated"
	impossible := desktopJSON(t, req)
	desktopRejectionBody(t, f.request("POST", path, impossible, digestHeaders(impossible)), 409, v1.CodeCapabilityUnavailable)
	if f.legacyStarts.Load()+f.legacyChecks.Load()+f.starts.Load()+f.queries.Load() != 0 {
		t.Fatal("rejected request touched a host driver")
	}
	// Digest covers whitespace and the final newline, byte for byte.
	withLF := append(data, '\n')
	checkDesktopNonDelivery(t, f.request("POST", path, withLF, digestHeaders(data)), 400, "invalid_request")
	headers := digestHeaders(withLF)
	headers.Set("Content-Type", "application/json; charset=UTF-8")
	if w := f.request("POST", path, withLF, headers); w.Code != 201 {
		t.Fatalf("strict creation with LF: %d %s", w.Code, w.Body)
	}
	if f.starts.Load() != 1 || f.legacyChecks.Load() != 0 {
		t.Fatal("expected one strict start only")
	}
}

func TestStrictDesktopPurposeAndSingleCandidate(t *testing.T) {
	f := newStrictFixture(t, "shared")
	f.allowHostDesktop = false
	req := desktopRequirement("shared")
	data := desktopJSON(t, req)
	for _, enabled := range []bool{false, true} {
		f.allowHostDesktop = enabled
		if enabled {
			f.authorize(t)
		}
		d, err := f.api.DiscoverDesktops(t.Context(), "local")
		if err != nil || len(d.Capabilities)+len(d.Displays) != 0 {
			t.Fatalf("unauthorized discovery: %+v %v", d, err)
		}
		desktopRejectionBody(t, f.request("POST", localDesktops+"/strict", data, digestHeaders(data)), 403, "denied")
		if w := f.request("POST", localDesktops, nil, nil); w.Code != 403 && w.Code != 409 {
			t.Fatalf("unauthorized legacy startup: %d", w.Code)
		}
	}
	if f.queries.Load()+f.legacyChecks.Load() != 0 {
		t.Fatal("checked readiness before authorization")
	}
	f.authorize(t, "shared")
	second := req.Require
	second.Actions = []v1.DesktopActionSpec{{Kind: "key", Key: "enter"}}
	f.offers = append(f.offers, second)
	req.Require.Actions = append(req.Require.Actions, second.Actions...)
	data = desktopJSON(t, req)
	desktopRejectionBody(t, f.request("POST", localDesktops+"/strict", data, digestHeaders(data)), 409, v1.CodeCapabilityUnavailable)
	if _, _, err := f.api.OpenStrictDesktop(t.Context(), "local", req); !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Fatalf("joined two offers: %v", err)
	}
	if err := os.Remove(f.file); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{localDesktops, localDesktops + "?include=capabilities"} {
		desktopRejectionBody(t, f.request("GET", path, nil, nil), 403, "denied")
	}
	desktopRejectionBody(t, f.request("POST", localDesktops, nil, nil), 403, "denied")
	if f.starts.Load()+f.legacyStarts.Load()+f.legacyChecks.Load() != 0 {
		t.Fatal("started an unauthorized desktop")
	}
}

// Production discovers these methods via a type assertion. Fail the server
// tests if a backend's signature changes and silently disables negotiation.
var (
	_ strictGuestBackend = (*machine.Docker)(nil)
	_ strictGuestBackend = (*machine.WSLC)(nil)
)

type strictTestGuest struct {
	*desktopAdmissionBackend
	f                       *strictFixture
	instance, image, worker string
	replaced                atomic.Bool
	discovered              atomic.Int32
}

func (g *strictTestGuest) DiscoverGuestDesktops(ctx context.Context, mid string) (v1.DesktopDiscovery, string, string, string, error) {
	g.discovered.Add(1)
	if mid != privateMachine {
		return v1.DesktopDiscovery{}, "", "", "", errors.New(privateError)
	}
	p := desktopRequirement("isolated").Require
	p.Actions = append(p.Actions, v1.DesktopActionSpec{Kind: "key", Key: "enter"})
	other := p
	other.AppID = "other.app"
	d := v1.DesktopDiscovery{Desktops: []v1.DesktopSession{}, Capabilities: []v1.DesktopProfile{p, other}}
	instance := g.instance
	if g.replaced.Load() && g.f.starts.Load() != 0 {
		instance = "new-run"
	}
	return d, g.image, g.worker, instance, ctx.Err()
}

func (g *strictTestGuest) StartStrictGuestDesktop(ctx context.Context, opts machine.StrictDesktopOptions, instance string) (*machine.StrictDesktopSession, v1.DesktopSession, error) {
	if instance != g.instance || len(opts.Discovery.Capabilities) != 1 || len(opts.Discovery.Capabilities[0].Actions) != 1 {
		return nil, v1.DesktopSession{}, errors.New("missing instance or unfiltered offers")
	}
	return g.f.start(ctx, opts)
}

func newStrictGuest(t *testing.T) *strictTestGuest {
	t.Helper()
	return newStrictFixture(t, "isolated").attachGuest()
}

func (f *strictFixture) attachGuest() *strictTestGuest {
	g := &strictTestGuest{desktopAdmissionBackend: &desktopAdmissionBackend{}, f: f, instance: "run-1", image: privateImage, worker: privateWorker}
	g.info = machine.ContainerInfo{Info: machine.Info{ID: privateMachine, Backend: "container", State: machine.Running}, Desktop: true, Image: "tag"}
	f.docker, f.containerRuntime = g, "docker"
	f.driver.binding.MachineID, f.driver.binding.IsolationID = privateMachine, "seat-1"
	return g
}

func TestStrictDesktopManagedEvidence(t *testing.T) {
	g := newStrictGuest(t)
	f := g.f
	ctx := t.Context()
	for _, fault := range []string{"unsupported", "image", "worker", "runtime", "instance", "stopped", "machine", "app", "action"} {
		f.docker, f.containerRuntime = g, "docker"
		g.info.State, g.instance, g.image, g.worker = machine.Running, "run-1", privateImage, privateWorker
		req := desktopRequirement("isolated")
		mid := privateMachine
		switch fault {
		case "unsupported":
			f.docker = g.desktopAdmissionBackend
		case "image":
			g.image = "tag"
		case "worker":
			g.worker = "obsolete"
		case "runtime":
			f.containerRuntime = "wslc"
		case "instance":
			g.instance = ""
		case "stopped":
			g.info.State = machine.Stopped
		case "machine":
			mid = strings.Repeat("c", 64)
		case "app":
			req.Require.AppID = "other.app"
		case "action":
			req.Require.Actions = []v1.DesktopActionSpec{{Kind: "key", Key: "enter"}}
		}
		body := desktopJSON(t, req)
		w := f.request("POST", "/v1/machines/"+mid+"/desktops/strict", body, digestHeaders(body))
		if w.Code != 409 && w.Code != 403 {
			t.Fatalf("%s: %d %s", fault, w.Code, w.Body)
		}
	}
	if f.starts.Load()+f.queries.Load()+f.legacyChecks.Load() != 0 {
		t.Fatal("missing isolated evidence reached startup or host")
	}
	h, info := f.open(t, "isolated")
	shot, err := h.Screenshot(ctx, info.Control.Token)
	if err != nil || shot.Width != info.Width || shot.ObservationID == "" || shot.ScaleFactor != 1.5 {
		t.Fatalf("private frame: %v", err)
	}
	req := desktopType(info.Control.Token, 1, shot.ObservationID)
	res, err := h.Action(ctx, req)
	if err != nil || res.Delivery != "unverified" || res.Retry == nil || *res.Retry || f.driver.sent.Load() != 1 {
		t.Fatalf("private action: %+v %v", res, err)
	}
	change := v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1}
	if _, err := h.Control(ctx, change, f.sign(t, info.ID, "manual", 1)); err == nil || errors.Is(err, client.ErrDesktopOutcomeUnknown) || f.driver.stopped.Load() != 0 {
		t.Fatalf("guest accepted a signature for local or changed control: %v", err)
	}
	signature, err := client.SignDesktopControl(f.key, privateMachine, info.ID, "manual", 1)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := h.Control(ctx, change, signature)
	if err != nil || grant.ControlOwner != "manual" || grant.ControlEpoch != 2 || grant.Token == info.Control.Token || f.driver.stopped.Load() != 1 {
		t.Fatalf("guest control transfer: %v", err)
	}
	f.rejectSockets(t, "/v1/machines/"+privateMachine+"/desktops/"+info.ID)
	if err := h.Close(ctx); err != nil || f.driver.closes.Load() != 1 || f.queries.Load()+f.legacyChecks.Load() != 0 {
		t.Fatalf("private close: %v", err)
	}
}

func TestStrictDesktopLiveGuestReplacement(t *testing.T) {
	for _, operation := range []string{"discovery", "action"} {
		t.Run(operation, func(t *testing.T) {
			g := newStrictGuest(t)
			f := g.f
			h, info := f.open(t, "isolated")
			shot, err := h.Screenshot(t.Context(), info.Control.Token)
			if err != nil {
				t.Fatal(err)
			}
			base := "/v1/machines/" + privateMachine + "/desktops/" + info.ID
			action := desktopJSON(t, desktopType(info.Control.Token, 1, shot.ObservationID))
			switch operation {
			case "discovery":
				// The replacement still has the same authorized image and worker.
				g.replaced.Store(true)
				listing, err := f.api.DiscoverDesktops(t.Context(), privateMachine)
				if err != nil || len(listing.Desktops) != 0 || len(listing.Capabilities) != 1 {
					t.Fatalf("discovery carried over an old session: %+v %v", listing, err)
				}
			case "action":
				// The live binding can change between observation and dispatch,
				// with no intervening discovery request.
				f.driver.replaced.Store(true)
				w := f.request("POST", base+"/actions", action, nil)
				if w.Code == http.StatusNotFound { // Idle revalidation may already have retired it.
					checkDesktopNonDelivery(t, w, 404, "not_found")
				} else {
					checkDesktopNonDelivery(t, w, 409, v1.CodeCapabilityUnavailable)
				}
			}
			waitDesktop(t, f.driver.closed)
			checkDesktopNonDelivery(t, f.request("POST", base+"/actions", action, nil), 404, "not_found")
			if f.driver.sent.Load() != 0 || f.driver.closes.Load() != 1 || f.starts.Load() != 1 || len(f.computerSessions(privateMachine, "desktop")) != 0 {
				t.Fatal("replacement reused a lease or left a live session")
			}
		})
	}
}

func TestStrictDesktopRegistrationAndTermination(t *testing.T) {
	for _, fault := range []string{"run replaced", "wrong receipt", "lost driver", "revoked", "expired source"} {
		t.Run(fault, func(t *testing.T) {
			g := newStrictGuest(t)
			f := g.f
			switch fault {
			case "run replaced":
				g.replaced.Store(true)
				if _, _, err := f.api.OpenStrictDesktop(t.Context(), privateMachine, desktopRequirement("isolated")); !errors.Is(err, v1.ErrCapabilityUnavailable) {
					t.Fatalf("registered replaced container: %v", err)
				}
			case "wrong receipt":
				f.authorize(t, "shared")
				f.driver.binding.MachineID, f.driver.binding.IsolationID = "local", ""
				f.startStrictHostDesktop = func(ctx context.Context, opts machine.StrictDesktopOptions) (*machine.StrictDesktopSession, v1.DesktopSession, error) {
					session, info, err := f.start(ctx, opts)
					info.ID = "other"
					return session, info, err
				}
				if _, _, err := f.api.OpenStrictDesktop(t.Context(), "local", desktopRequirement("shared")); !errors.Is(err, v1.ErrCapabilityUnavailable) {
					t.Fatalf("registered another session: %v", err)
				}
			default:
				h, info := f.open(t, "isolated")
				if fault == "lost driver" {
					close(f.driver.done)
				} else {
					if fault == "revoked" {
						f.authorize(t)
					} else if err := os.Remove(f.file); err != nil {
						t.Fatal(err)
					}
					if _, err := h.Screenshot(t.Context(), info.Control.Token); err == nil || strings.Contains(err.Error(), f.file) || f.driver.shots.Load() != 0 {
						t.Fatalf("post-revocation observation: %v", err)
					}
				}
			}
			waitDesktop(t, f.driver.closed)
			if err := f.Close(); err != nil || f.driver.closes.Load() != 1 || f.starts.Load() != 1 {
				t.Fatalf("cleanup: %v", err)
			}
		})
	}
}

func waitDesktop(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("desktop operation did not terminate")
	}
}

func TestStrictDesktopListsAndLegacyExclusion(t *testing.T) {
	f := newStrictFixture(t, "shared", "legacy")
	h, info := f.open(t, "shared")
	if _, _, err := f.api.OpenStrictDesktop(t.Context(), "local", desktopRequirement("shared")); err == nil {
		t.Fatal("second desktop admitted")
	}
	if w := f.request("POST", localDesktops, nil, nil); w.Code != http.StatusConflict || f.legacyStarts.Load() != 0 || f.starts.Load() != 1 {
		t.Fatal("legacy admission bypassed the desktop limit")
	}
	for _, expanded := range []bool{false, true} {
		path := localDesktops
		if expanded {
			path += "?include=capabilities"
		}
		w := f.request("GET", path, nil, nil)
		var list struct {
			Desktops []v1.DesktopSession `json:"desktops"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || w.Code != 200 || len(list.Desktops) != 1 {
			t.Fatalf("list: %v %s", err, w.Body)
		}
		s := list.Desktops[0]
		if s.ID != info.ID || s.Control.Token != "" || strings.Contains(w.Body.String(), info.Control.Token) || (s.Bound != nil) != expanded || strings.Contains(w.Body.String(), `"capabilities"`) != expanded {
			t.Fatal("incorrect list shape or token exposed")
		}
	}
	if _, err := h.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.api.DesktopControl(t.Context(), "local", info.ID, "manual"); err == nil {
		t.Fatal("legacy control accepted")
	}
	if _, err := f.api.DesktopActionResult(t.Context(), "local", info.ID, v1.DesktopAction{Kind: "type", Text: "legacy", ControlToken: info.Control.Token}); err == nil {
		t.Fatal("legacy action accepted")
	}
	f.rejectSockets(t, localDesktops+"/"+info.ID)
	if err := h.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if f.driver.sent.Load() != 0 || f.driver.stopped.Load() != 0 || f.legacyChecks.Load() != 0 {
		t.Fatal("legacy access changed a negotiated session")
	}
}

func TestStrictDesktopCloseFailure(t *testing.T) {
	for _, explicit := range []bool{true, false} {
		f := newStrictFixture(t, "shared")
		f.driver.closeErr = errors.New(privateError)
		h, _ := f.open(t, "shared")
		if explicit {
			if err := h.Close(t.Context()); !errors.Is(err, client.ErrDesktopOutcomeUnknown) || strings.Contains(err.Error(), "private") {
				t.Fatalf("failed close: %v", err)
			}
		} else {
			close(f.driver.done)
			waitDesktop(t, f.driver.closed)
		}
		if err := f.Close(); !errors.Is(err, f.driver.closeErr) {
			t.Fatalf("teardown error lost: %v", err)
		}
		if f.driver.closes.Load() != 1 || len(f.computerSessions("local", "desktop")) != 0 {
			t.Fatal("close replayed or leaked a handle")
		}
	}
}
