package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/desktopauth"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

func TestStrictDesktopReadOnlyAndTargeted(t *testing.T) {
	for _, policy := range []string{"read_only", "targeted"} {
		t.Run(policy, func(t *testing.T) {
			ctx := t.Context()
			f := newStrictFixture(t, policy)
			f.driver.verifies = true
			d, err := f.api.DiscoverDesktops(ctx, "local")
			if err != nil || len(d.Capabilities) != 1 || d.Capabilities[0].InputPolicy != policy || len(d.Displays) != 1 || f.starts.Load() != 0 {
				t.Fatalf("purpose-filtered discovery: %+v %v", d, err)
			}
			if w := f.request("POST", localDesktops, nil, nil); w.Code != http.StatusMethodNotAllowed {
				t.Fatalf("unversioned creation route remains available: HTTP %d", w.Code)
			}
			h, info := f.open(t, policy)
			base, token := localDesktops+"/"+info.ID, info.Control.Token
			f.rejectSockets(t, base)
			if policy == "read_only" {
				if token != "" || info.Control.Mode != policy || info.ControlOwner != "" || info.ControlEpoch != 0 || info.ObservationNeeded {
					t.Fatal("read-only lease issued")
				}
				w := f.request("GET", localDesktops+"?include=capabilities", nil, nil)
				if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"control":{"mode":"read_only","token":""}`) || strings.Contains(w.Body.String(), "controlOwner") || strings.Contains(w.Body.String(), "controlEpoch") || strings.Contains(w.Body.String(), "observationNeeded") {
					t.Fatalf("read-only discovery: %s", w.Body)
				}
				bad := http.Header{v1.DesktopControlTokenHeader: {"private-token"}}
				desktopRejectionBody(t, f.request("GET", base+"/snapshot", nil, bad), 400, "invalid_request")
			}
			headers := http.Header{}
			if token != "" {
				headers.Set(v1.DesktopControlTokenHeader, token)
			}
			for _, query := range []string{"includeTree=true", "windowId=w:1", "windowId=w:1&includeTree=false", "includeTree=1&windowId=w:1", "includeTree=true&windowTitle=x", "role=", "name=%ff", "unknown=1", "control_token=x", "windowId=a&windowId=b", "includeTree=true&windowId=w:1&maxDepth=0"} {
				desktopRejectionBody(t, f.request("GET", base+"/snapshot?"+query, nil, headers), 400, "invalid_request")
			}
			desktopRejectionBody(t, f.request("GET", base+"/screenshot", nil, headers), 409, v1.CodeCapabilityUnavailable)
			desktopRejectionBody(t, f.request("GET", base+"/snapshot?includeTree=true&windowId=w:1", nil, headers), 409, v1.CodeElementStale)
			windows, err := h.Snapshot(ctx, token, v1.DesktopElementQuery{})
			if err != nil || len(windows.Windows) != 1 {
				t.Fatalf("list windows: %v", err)
			}
			q := v1.DesktopElementQuery{WindowID: windows.Windows[0].ID, IncludeTree: true, MaxDepth: 2, MaxElements: 4, Role: "textbox"}
			tree, err := h.Snapshot(ctx, token, q)
			if err != nil || len(tree.Elements) != 1 || tree.ElementsWindowID != q.WindowID {
				t.Fatalf("read explicit window: %v", err)
			}
			if policy == "targeted" {
				a := v1.DesktopStrictAction{Kind: "set_value", Mode: "accessibility", Text: new(""), Ref: tree.Elements[0].Ref, WindowID: q.WindowID, ObservationID: tree.ObservationID, ExpectedEpoch: 1, ControlToken: token}
				if a.Ref == "native" {
					t.Fatal("driver reference exposed")
				}
				result, err := h.Action(ctx, a)
				if err != nil || result.Method != "accessibility" || result.Delivery != "verified" {
					t.Fatalf("targeted receipt: %+v %v", result, err)
				}
				sent := <-f.driver.actions
				if sent.Ref != "native" || sent.WindowID != q.WindowID || sent.ControlToken != "" || sent.Text == nil || *sent.Text != "" {
					t.Fatal("incorrect targeted dispatch")
				}
				checkDesktopNonDelivery(t, f.request("POST", base+"/actions", desktopJSON(t, a), nil), 409, v1.CodeElementStale)
			} else {
				checkDesktopNonDelivery(t, f.request("POST", base+"/control", []byte(`{"mode":"manual"}`), nil), 400, "invalid_request")
				checkDesktopNonDelivery(t, f.request("POST", base+"/actions", []byte(`{"kind":"type","text":""}`), nil), 400, "invalid_request")
				checkDesktopNonDelivery(t, f.request("POST", base+"/actions", desktopJSON(t, desktopType("none", 1, tree.ObservationID)), nil), 403, "denied")
				signed := http.Header{desktopauth.AuthorizationHeader: {f.sign(t, info.ID, "manual", 1)}}
				checkDesktopNonDelivery(t, f.request("POST", base+"/control", []byte(`{"owner":"manual","expectedEpoch":1}`), signed), 403, "denied")
				if f.driver.sent.Load()+f.driver.stopped.Load() != 0 {
					t.Fatal("read-only session issued input")
				}
			}
			if _, err := h.Snapshot(ctx, token, v1.DesktopElementQuery{}); err != nil {
				t.Fatal(err)
			}
			f.driver.failTree.Store(true)
			if _, err := h.Snapshot(ctx, token, q); err == nil || strings.Contains(err.Error(), "private") || f.driver.trees.Load() != 2 || f.driver.shots.Load() != 0 {
				t.Fatalf("failed tree lookup fell back or leaked a driver error: %v", err)
			}
			if err := h.Close(ctx); err != nil {
				t.Fatalf("close: %v", err)
			}
		})
	}
}

func (f *strictFixture) transfer(t *testing.T, h *client.StrictDesktop, sid, owner string, epoch uint64, token string) v1.DesktopControlResult {
	t.Helper()
	req := v1.DesktopStrictControl{Owner: owner, ExpectedEpoch: epoch, ControlToken: token}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	result, err := h.Control(ctx, req, f.sign(t, sid, owner, epoch))
	if err != nil || result.Token == "" || result.Token == token || result.ControlEpoch != epoch+1 || result.Mode != owner || !result.ObservationNeeded {
		t.Fatalf("transfer to %s: %v", owner, err)
	}
	return result
}

func TestStrictDesktopSignedControlAndReplay(t *testing.T) {
	f := newStrictFixture(t, "shared")
	h, info := f.open(t, "shared")
	ctx := t.Context()
	base := localDesktops + "/" + info.ID
	path := base + "/control"
	body := []byte(`{"owner":"manual","expectedEpoch":1}`)
	sig := f.sign(t, info.ID, "manual", 1)
	for _, values := range [][]string{nil, {sig, sig}, {info.Control.Token}, {f.sign(t, "other", "manual", 1)}, {f.sign(t, info.ID, "agent", 1)}, {f.sign(t, info.ID, "manual", 2)}} {
		checkDesktopNonDelivery(t, f.request("POST", path, body, http.Header{desktopauth.AuthorizationHeader: values}), 403, "denied")
	}
	valid := http.Header{desktopauth.AuthorizationHeader: {sig}}
	for _, invalid := range []string{`{"mode":"manual"}`, `{"owner":"manual","expectedEpoch":1,"mode":"manual"}`, `{"owner":"manual","owner":"manual","expectedEpoch":1}`, `{"Owner":"manual","expectedEpoch":1}`} {
		checkDesktopNonDelivery(t, f.request("POST", path, []byte(invalid), valid), 400, "invalid_request")
	}
	checkDesktopNonDelivery(t, f.request("POST", path+"?owner=agent", body, valid), 400, "invalid_request")
	if f.driver.stopped.Load() != 0 {
		t.Fatal("unauthorized request entered the handoff")
	}
	manual := f.transfer(t, h, info.ID, "manual", 1, "")
	checkDesktopNonDelivery(t, f.request("POST", path, body, valid), 403, "denied")
	checkDesktopNonDelivery(t, f.request("POST", path, []byte(`{"owner":"agent","expectedEpoch":2,"control_token":"private-token"}`), http.Header{desktopauth.AuthorizationHeader: {f.sign(t, info.ID, "agent", 2)}}), 403, "denied")
	checkDesktopNonDelivery(t, f.request("POST", base+"/actions", desktopJSON(t, desktopType(manual.Token, 2, "old")), nil), 409, v1.CodeObservationRequired)
	shot, err := h.Screenshot(ctx, manual.Token)
	if err != nil {
		t.Fatal(err)
	}
	a := desktopType(manual.Token, 2, shot.ObservationID)
	result, err := h.Action(ctx, a)
	if err != nil || result.ControlOwner != "manual" || result.ControlEpoch != 2 || f.driver.sent.Load() != 1 {
		t.Fatalf("normal manual observation or action disconnected: %v", err)
	}
	checkDesktopNonDelivery(t, f.request("POST", base+"/actions", desktopJSON(t, a), nil), 409, v1.CodeObservationRequired)
	newManual := f.transfer(t, h, info.ID, "manual", 2, "")
	if manual.Token == newManual.Token {
		t.Fatal("reclaim retained old lease")
	}
	old := http.Header{v1.DesktopControlTokenHeader: {manual.Token}}
	desktopRejectionBody(t, f.request("GET", base+"/screenshot", nil, old), 403, "denied")
	agent := f.transfer(t, h, info.ID, "agent", 3, newManual.Token)
	checkDesktopNonDelivery(t, f.request("POST", base+"/actions", desktopJSON(t, desktopType(agent.Token, 4, shot.ObservationID)), nil), 409, v1.CodeObservationRequired)
	if f.driver.sent.Load() != 1 || f.driver.stopped.Load() != 3 {
		t.Fatal("unexpected repeated dispatch or transfer")
	}
}

func TestStrictDesktopObservationAndActionEnvelope(t *testing.T) {
	f := newStrictFixture(t, "shared")
	h, info := f.open(t, "shared")
	base := localDesktops + "/" + info.ID
	token := info.Control.Token
	tokens := http.Header{v1.DesktopControlTokenHeader: {token}}
	for _, suffix := range []string{"?maxWidth=0", "?region=0,0,1000,1000", "?control_token=x", "?displayId=", "?displayId=display-1&displayId=display-1", "?displayid=display-1", "?foo=x", "?a=%zz"} {
		desktopRejectionBody(t, f.request("GET", base+"/screenshot"+suffix, nil, tokens), 400, "invalid_request")
	}
	for _, headers := range []http.Header{{v1.DesktopControlTokenHeader: {""}}, {v1.DesktopControlTokenHeader: {token, token}}, {v1.DesktopControlTokenHeader: {token + ",other"}}, {desktopauth.AuthorizationHeader: {token}}, {"X-Desktop-Control-Epoch": {"1"}}} {
		desktopRejectionBody(t, f.request("GET", base+"/screenshot", nil, headers), 400, "invalid_request")
	}
	desktopRejectionBody(t, f.request("GET", base+"/screenshot", nil, nil), 403, "denied")
	desktopRejectionBody(t, f.request("GET", base+"/screenshot", []byte(`{}`), tokens), 400, "invalid_request")
	if f.driver.shots.Load() != 0 {
		t.Fatal("invalid envelope reached capture")
	}
	shot, err := h.Screenshot(t.Context(), token)
	if err != nil {
		t.Fatal(err)
	}
	a := desktopType(token, 1, shot.ObservationID)
	body := desktopJSON(t, a)
	for _, malformed := range []string{string(body) + `{}`, strings.Replace(string(body), "expectedEpoch", "ExpectedEpoch", 1), strings.Replace(string(body), "\"text\":", "\"text\":\"one\",\"text\":", 1)} {
		checkDesktopNonDelivery(t, f.request("POST", base+"/actions", []byte(malformed), nil), 400, "invalid_request")
	}
	checkDesktopNonDelivery(t, f.request("POST", base+"/actions", body, tokens), 400, "invalid_request")
	checkDesktopNonDelivery(t, f.request("POST", base+"/actions?token=x", body, nil), 400, "invalid_request")
	for _, dispatched := range []bool{false, true} {
		f.driver.beforeSend.Store(!dispatched)
		f.driver.afterSend.Store(dispatched)
		_, err := h.Action(t.Context(), a)
		var failure *client.APIError
		if !errors.As(err, &failure) || errors.Is(err, client.ErrDesktopOutcomeUnknown) != dispatched || strings.Contains(err.Error(), "private") || failure.Detail.Retry == nil || *failure.Detail.Retry {
			t.Fatalf("sent=%v, receipt: %v", dispatched, err)
		}
		if dispatched && (failure.Status != 503 || failure.Detail.Code != v1.CodeOutcomeUnknown || failure.Detail.Delivery != "") || !dispatched && failure.Detail.Delivery != v1.DesktopDeliveryNotDelivered {
			t.Fatalf("sent=%v, incorrect delivery: %+v", dispatched, failure)
		}
		checkDesktopNonDelivery(t, f.request("POST", base+"/actions", desktopJSON(t, a), nil), 409, v1.CodeObservationRequired)
		if !dispatched {
			shot, err = h.Screenshot(t.Context(), token)
			if err != nil {
				t.Fatal(err)
			}
			a.ObservationID = shot.ObservationID
		}
	}
	if f.driver.sent.Load() != 1 || f.driver.stopped.Load() != 1 {
		t.Fatal("replayed an action after an error")
	}
}

type expiringDesktopWriter struct {
	*httptest.ResponseRecorder
	invalidate func()
}

func (w expiringDesktopWriter) SetWriteDeadline(time.Time) error {
	w.invalidate()
	return nil
}

func TestStrictDesktopDropsStaleResponse(t *testing.T) {
	for policy, route := range map[string]string{"shared": "screenshot", "isolated": "screenshot", "read_only": "snapshot"} {
		for _, fault := range []string{"invalidated", "revoked", "replaced"} {
			t.Run(policy+"/"+fault, func(t *testing.T) {
				f := newStrictFixture(t, policy)
				if policy == "isolated" {
					f.attachGuest()
				}
				_, info := f.open(t, policy)
				c := f.computerSessions(info.MachineID, "desktop")[0]
				r := desktopHTTP("GET", "/v1/machines/"+info.MachineID+"/desktops/"+info.ID+"/"+route, nil, nil)
				if info.Control.Token != "" {
					r.Header.Set(v1.DesktopControlTokenHeader, info.Control.Token)
				}
				// Change the binding only after capture, at the HTTP write boundary.
				w := expiringDesktopWriter{httptest.NewRecorder(), func() {
					switch fault {
					case "revoked":
						f.authorize(t)
					case "replaced":
						f.driver.replaced.Store(true)
					default:
						c.strict.Invalidate(machine.ErrDesktopStaleObservation)
					}
				}}
				f.ServeHTTP(w, r)
				switch fault {
				case "revoked":
					desktopRejectionBody(t, w.ResponseRecorder, 403, "denied")
					waitDesktop(t, f.driver.closed)
				case "replaced":
					desktopRejectionBody(t, w.ResponseRecorder, 409, v1.CodeCapabilityUnavailable)
					waitDesktop(t, f.driver.closed)
				default:
					desktopRejectionBody(t, w.ResponseRecorder, 409, v1.CodeObservationRequired)
				}
				for key := range w.Header() {
					if strings.HasPrefix(key, "X-Desktop-") {
						t.Fatalf("stale observation header escaped: %s", key)
					}
				}
				if w.Header().Get("Content-Type") != "application/json" || strings.Contains(w.Body.String(), "w:1") || strings.Contains(w.Body.String(), info.DisplayID) {
					t.Fatal("stale observation data escaped")
				}
			})
		}
	}
}

func TestStrictDesktopPermissionLossAtDispatch(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{machine.ErrDesktopCapturePermissionRequired, "screen_recording_permission_required"},
		{machine.ErrDesktopInputPermissionRequired, "accessibility_permission_required"},
	} {
		for _, phase := range []string{"before", "after"} {
			t.Run(tc.code+"/"+phase, func(t *testing.T) {
				f := newStrictFixture(t, "shared")
				f.driver.bindingFailure = func(target machine.StrictDesktopTarget) error {
					if phase == "before" && target.Action.Kind != "" || f.driver.sent.Load() != 0 {
						return errors.Join(machine.ErrDesktopEvidenceLost, v1.ErrCapabilityUnavailable, machine.ErrDesktopAccessibilityUnavailable, tc.err, errors.New(privateError))
					}
					return nil
				}
				h, state := f.open(t, "shared")
				shot, err := h.Screenshot(t.Context(), state.Control.Token)
				if err != nil {
					t.Fatal(err)
				}
				body := desktopJSON(t, desktopType(state.Control.Token, state.ControlEpoch, shot.ObservationID))
				w := f.request("POST", localDesktops+"/"+state.ID+"/actions", body, nil)
				waitDesktop(t, f.driver.closed)
				if phase == "before" {
					checkDesktopNonDelivery(t, w, 403, tc.code)
					if f.driver.sent.Load() != 0 {
						t.Fatal("input sent after permission loss")
					}
				} else {
					e := desktopRejectionBody(t, w, 503, v1.CodeOutcomeUnknown)
					if e.Retry == nil || *e.Retry || e.Delivery != "" || f.driver.sent.Load() != 1 {
						t.Fatalf("unknown result misreported or replayed: %+v", e)
					}
				}
			})
		}
	}
}
