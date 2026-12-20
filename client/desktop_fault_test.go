package client

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func requireUnknown(t *testing.T, err error) {
	t.Helper()
	var api *APIError
	if !errors.Is(err, ErrDesktopOutcomeUnknown) || !errors.As(err, &api) || api.Detail.Code != v1.CodeOutcomeUnknown ||
		api.Detail.Retry == nil || *api.Detail.Retry || api.Detail.Delivery != "" {
		t.Fatalf("want outcome_unknown, retry:false and no delivery claim, got %v", err)
	}
}

func TestStrictDiscoveryNoFallback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	req := strictRequest("isolated")
	old := strictSession(req)
	old.Bound = nil
	legacy := map[string]any{"desktops": []v1.DesktopSession{old}}
	for name, response := range map[string]any{
		"legacy list": legacy, "legacy empty list": `{"desktops":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			step := desktopStep{route: strictList, reply: response}
			c := desktopScript(t, step)
			if _, err := c.DiscoverDesktops(ctx, "m"); err == nil {
				t.Fatal("accepted a discovery response without capabilities")
			}
			c = desktopScript(t, step)
			if h, _, err := c.OpenStrictDesktop(ctx, "m", req); h != nil || err == nil {
				t.Fatalf("opened a desktop from an incompatible discovery response: %v", err)
			}
		})
	}
	first, second := req.Require, req.Require
	first.Actions, second.Actions = first.Actions[:1], second.Actions[1:]
	split := strictOffer(req)
	split.Capabilities = []v1.DesktopProfile{first, second}
	for name, response := range map[string]any{
		"empty offers": `{"desktops":[],"capabilities":[]}`, "split": split,
	} {
		t.Run(name, func(t *testing.T) {
			step := desktopStep{route: strictList, reply: response}
			c := desktopScript(t, step, step)
			d, err := c.DiscoverDesktops(ctx, "m")
			if err != nil || !errors.Is(d.Match(req), v1.ErrCapabilityUnavailable) {
				t.Fatalf("discovery = %+v, %v", d, err)
			}
			if h, _, err := c.OpenStrictDesktop(ctx, "m", req); h != nil || !errors.Is(err, v1.ErrCapabilityUnavailable) {
				t.Fatalf("created without exact match: %v", err)
			}
		})
	}
	listed := strictSession(req)
	leaked := strictOffer(req)
	leaked.Desktops = []v1.DesktopSession{listed}
	listed.Control.Token = ""
	other := strictOffer(req)
	other.Desktops = []v1.DesktopSession{listed}
	other.Desktops[0].MachineID = "other"
	missingDisplay := strictOffer(strictRequest("shared"))
	missingDisplay.Displays = nil
	for name, response := range map[string]any{
		"leaked negotiated token": leaked, "wrong machine": other,
		"legacy with binding": map[string]any{"desktops": []v1.DesktopSession{listed}},
		"partial":             `{"desktops":[],"capabilities":[{}]}`, "duplicate": `{"desktops":[],"capabilities":[],"capabilities":[]}`,
		"trailing": wireJSON(t, strictOffer(req)) + `{}`, "missing display": missingDisplay,
	} {
		t.Run(name, func(t *testing.T) {
			c := desktopScript(t, desktopStep{route: strictList, reply: response})
			if d, err := c.DiscoverDesktops(ctx, "m"); err == nil || d.Capabilities != nil || d.Desktops != nil {
				t.Fatalf("accepted partial discovery: %+v, %v", d, err)
			}
		})
	}
	c := desktopScript(t)
	if _, _, err := c.OpenStrictDesktop(ctx, "../local", req); err == nil {
		t.Fatal("unsafe machine path accepted")
	}
	if _, _, err := c.OpenStrictDesktop(ctx, "m", v1.DesktopStrictCreate{}); err == nil {
		t.Fatal("empty requirement accepted")
	}
}

func TestStrictDesktopReadinessRejectsUnusableHandleStates(t *testing.T) {
	for name, setState := range map[string]func(*desktopState){
		"closed":         func(state *desktopState) { state.closed = true },
		"uncertain":      func(state *desktopState) { state.uncertain = true },
		"refresh failed": func(state *desktopState) { state.refreshErr = errors.New("refresh failed") },
		"transferring":   func(state *desktopState) { state.transferring = true },
		"expired":        func(state *desktopState) { state.expires = time.Now().Add(-time.Second) },
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := openScript(t, strictRequest("isolated"))
			setState(h.state)
			err := h.state.ready()
			if err == nil {
				t.Fatal("unusable desktop handle state was accepted")
			}
			if name == "uncertain" && !errors.Is(err, ErrDesktopOutcomeUnknown) {
				t.Fatalf("uncertain desktop returned %v", err)
			}
		})
	}
}

func TestStrictRefreshRejectsBusyAndExpiredHandleStates(t *testing.T) {
	for name, setState := range map[string]func(*desktopState){
		"closed":       func(state *desktopState) { state.closed = true },
		"transferring": func(state *desktopState) { state.transferring = true },
		"active request": func(state *desktopState) {
			state.active = new(v1.DesktopSession)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := openScript(t, strictRequest("isolated"))
			setState(h.state)
			if _, err := h.Refresh(t.Context()); err == nil {
				t.Fatal("refresh started while the handle was busy")
			}
		})
	}

	request := strictRequest("isolated")
	listed := strictSession(request)
	listed.Control.Token = ""
	discovery := strictOffer(request)
	discovery.Desktops = []v1.DesktopSession{listed}
	h, _ := openScript(t, request, desktopStep{route: strictList, reply: discovery})
	h.state.expires = time.Now().Add(-time.Second)
	if session, err := h.Refresh(t.Context()); err == nil || session.ID != "" {
		t.Fatalf("expired desktop refreshed: %+v %v", session, err)
	}
}

func TestStrictCreationRejectsTamperingWithoutDelete(t *testing.T) {
	t.Parallel()
	req := strictRequest("isolated")
	valid := wireJSON(t, strictSession(req))
	for name, change := range map[string]func(*v1.DesktopSession){
		"id":        func(s *v1.DesktopSession) { s.ID = "../other" },
		"machine":   func(s *v1.DesktopSession) { s.MachineID = "other" },
		"kind":      func(s *v1.DesktopSession) { s.Kind = "browser" },
		"expired":   func(s *v1.DesktopSession) { s.ExpiresAt = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339) },
		"zone hour": func(s *v1.DesktopSession) { s.ExpiresAt = "2099-12-14T12:00:00+24:00" },
		"zone mins": func(s *v1.DesktopSession) { s.ExpiresAt = "2099-12-14T12:00:00+01:60" },
		"one digit": func(s *v1.DesktopSession) { s.ExpiresAt = "2099-12-14T1:00:00Z" },
		"no bound":  func(s *v1.DesktopSession) { s.Bound = nil },
		"wrong app": func(s *v1.DesktopSession) { s.Bound.AppID = "other" },
		"less":      func(s *v1.DesktopSession) { s.Bound.Actions = s.Bound.Actions[:1] },
		"more": func(s *v1.DesktopSession) {
			s.Bound.Actions = append(s.Bound.Actions, v1.DesktopActionSpec{Kind: "key", Key: "a"})
		},
		"geometry":       func(s *v1.DesktopSession) { s.Width++ },
		"display":        func(s *v1.DesktopSession) { s.DisplayID = "" },
		"token":          func(s *v1.DesktopSession) { s.Control.Token = "" },
		"epoch":          func(s *v1.DesktopSession) { s.ControlEpoch++ },
		"owner":          func(s *v1.DesktopSession) { s.ControlOwner = "manual" },
		"no observation": func(s *v1.DesktopSession) { s.ObservationNeeded = false },
	} {
		t.Run(name, func(t *testing.T) {
			bad := strictSession(strictRequest("isolated"))
			change(&bad)
			checkOpenUnknown(t, req, strictOffer(req), desktopStep{status: 201, reply: bad})
		})
	}
	for name, step := range map[string]desktopStep{
		"200": {reply: valid}, "204": {status: 204}, "truncated": {status: 201, reply: valid[:len(valid)-1]},
		"duplicate ID": {status: 201, reply: `{"id":"other",` + valid[1:]}, "timeout": {failure: context.DeadlineExceeded},
		"old server": {status: 405, reply: "method not allowed"},
		"redirect":   {status: 307, modify: func(r *http.Response) { r.Header.Set("Location", strictRoot) }},
	} {
		t.Run(name, func(t *testing.T) { checkOpenUnknown(t, req, strictOffer(req), step) })
	}
	listed := strictSession(req)
	listed.Control.Token = ""
	d := strictOffer(req)
	d.Desktops = []v1.DesktopSession{listed}
	checkOpenUnknown(t, req, d, desktopStep{status: 201, reply: valid})
	shared := strictRequest("shared")
	changed := strictSession(shared)
	changed.Displays = strictOffer(shared).Displays
	changed.Displays[0].ScaleFactor = 2
	checkOpenUnknown(t, shared, strictOffer(shared), desktopStep{status: 201, reply: changed})
	read := strictRequest("read_only")
	leaked := strictSession(read)
	leaked.Control.Token = "leaked"
	checkOpenUnknown(t, read, strictOffer(read), desktopStep{status: 201, reply: leaked})
}

func checkOpenUnknown(t *testing.T, req v1.DesktopStrictCreate, d v1.DesktopDiscovery, step desktopStep) {
	t.Helper()
	step.route, step.body = strictOpen, req
	c := desktopScript(t, desktopStep{route: strictList, reply: d}, step)
	h, created, err := c.OpenStrictDesktop(t.Context(), "m", req)
	requireUnknown(t, err)
	if h != nil || created.ID != "" || created.Control.Token != "" {
		t.Fatalf("exposed uncertain creation: %+v", created)
	}
}

func TestStrictActionFaultsConsumeOnce(t *testing.T) {
	t.Parallel()
	valid := wireJSON(t, strictReceipt("agent", 1))
	denied := `{"code":"element_stale","message":"lost","delivery":"not_delivered","retry":false}`
	for name, step := range map[string]desktopStep{
		"204": {status: 204}, "wrong status": {status: 201, reply: valid}, "empty": {}, "timeout": {failure: context.DeadlineExceeded},
		"disconnect": {failure: io.ErrUnexpectedEOF}, "trailing JSON": {reply: valid + "{}"}, "truncated": {reply: valid[:len(valid)-1]},
		"retry omitted": {reply: strings.Replace(valid, `,"retry":false`, "", 1)}, "retry true": {reply: strings.Replace(valid, "false", "true", 1)},
		"wrong display": {reply: strings.Replace(valid, `"d"`, `"other"`, 1)}, "wrong lease": {reply: strictReceipt("manual", 2)},
		"wrong method":          {reply: strings.Replace(valid, "input", "accessibility", 1)},
		"unknown":               {status: 503, reply: `{"code":"outcome_unknown","message":"transport lost","retry":false}`},
		"unproven error":        {status: 409, reply: `{"code":"conflict","message":"lost"}`},
		"truncated rejection":   {status: 409, reply: denied[:len(denied)-1]},
		"no retry in rejection": {status: 409, reply: strings.Replace(denied, `,"retry":false`, "", 1)},
		"late error":            {status: 409, reply: denied, modify: func(r *http.Response) { r.Trailer = http.Header{"Gam-Error": {"lost"}} }},
		"body close error": {status: 409, modify: func(r *http.Response) {
			r.Body = &responseBody{Reader: strings.NewReader(denied), closeErr: io.ErrClosedPipe}
		}},
		"wrong type": {reply: valid, modify: func(r *http.Response) { r.Header.Set("Content-Type", "text/plain") }},
		"303":        {status: 303, modify: func(r *http.Response) { r.Header.Set("Location", strictRoot) }},
	} {
		t.Run(name, func(t *testing.T) {
			step.route, step.body = strictAction, strictClick()
			h, _ := openScript(t, strictRequest("isolated"), frameStep(t, "t1", "o1"), step)
			if _, err := h.Screenshot(t.Context(), "t1"); err != nil {
				t.Fatal(err)
			}
			got, err := h.Action(t.Context(), strictClick())
			requireUnknown(t, err)
			if got.OK || got.Delivery != "" || step.failure != nil && !errors.Is(err, step.failure) {
				t.Fatalf("invalid delivery or lost cause: %+v, %v", got, err)
			}
			if _, err := h.Action(t.Context(), strictClick()); err == nil {
				t.Fatal("old observation accepted after uncertain action")
			}
		})
	}
	h, _ := openScript(t, strictRequest("isolated"), frameStep(t, "t1", "o1"),
		desktopStep{route: strictAction, body: strictClick(), status: 409, reply: denied})
	if _, err := h.Screenshot(t.Context(), "t1"); err != nil {
		t.Fatal(err)
	}
	_, err := h.Action(t.Context(), strictClick())
	var api *APIError
	if errors.Is(err, ErrDesktopOutcomeUnknown) || !errors.As(err, &api) || api.Detail.Delivery != "not_delivered" || api.Detail.Retry == nil || *api.Detail.Retry {
		t.Fatalf("lost explicit non-delivery: %v", err)
	}
}

func TestStrictTransferFaultsFreezeWriter(t *testing.T) {
	t.Parallel()
	pub, key := desktopOperator(t)
	req := v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1}
	valid := strictTransfer("manual", "t2", 2)
	wrongID := valid
	wrongID.ID = "other"
	for name, step := range map[string]desktopStep{
		"wrong session": {reply: wrongID}, "wrong owner": {reply: strictTransfer("agent", "t2", 2)},
		"reused": {reply: strictTransfer("manual", "t1", 2)}, "skipped epoch": {reply: strictTransfer("manual", "t2", 3)},
		"legacy": {reply: `{"mode":"manual","token":"t2"}`}, "204": {status: 204}, "wrong status": {status: 201, reply: valid},
		"timeout": {failure: context.DeadlineExceeded}, "missing": {},
	} {
		t.Run(name, func(t *testing.T) {
			step.route, step.body, step.authorize = strictControl, req, pub
			h, _ := openScript(t, strictRequest("isolated"), frameStep(t, "t1", "o1"), step)
			if _, err := h.Screenshot(t.Context(), "t1"); err != nil {
				t.Fatal(err)
			}
			got, err := transferWithKey(t.Context(), h, key, req)
			requireUnknown(t, err)
			if !reflect.DeepEqual(got, v1.DesktopControlResult{}) {
				t.Fatalf("unverified receipt exposed: %+v", got)
			}
			_, err = h.Action(t.Context(), strictClick())
			requireUnknown(t, err)
			_, err = transferWithKey(t.Context(), h, key, req)
			requireUnknown(t, err)
		})
	}
}

func TestStrictRefreshRequiresFreshManualAuthorization(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pub, key := desktopOperator(t)
	req := strictRequest("shared")
	s := strictSession(req)
	listed := s
	listed.Control = v1.DesktopControl{Mode: "manual"}
	listed.ControlOwner, listed.ControlEpoch = "manual", 2
	d := strictOffer(req)
	d.Desktops = []v1.DesktopSession{listed}
	claim := v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 2}
	control := desktopStep{route: strictControl, body: claim, authorize: pub, reply: strictTransfer("manual", "t3", 3)}
	c := desktopScript(t,
		desktopStep{route: strictList, reply: strictOffer(req)}, desktopStep{route: strictOpen, body: req, status: 201, reply: s},
		frameStep(t, "t1", "o1"), desktopStep{route: strictList, reply: d}, control, frameStep(t, "t3", "o3"),
		desktopStep{route: strictList, reply: d},
	)
	h, _, err := c.OpenStrictDesktop(ctx, "m", req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Screenshot(ctx, "t1"); err != nil {
		t.Fatal(err)
	}
	current, err := h.Refresh(ctx)
	if err != nil || current.Control.Token != "" || current.ControlEpoch != 2 || current.ControlOwner != "manual" {
		t.Fatalf("physical takeover state: %+v, %v", current, err)
	}
	for _, token := range []string{"", "t1", "t2"} {
		if _, err := h.Screenshot(ctx, token); err == nil {
			t.Fatalf("acquired control via listing and token %q", token)
		}
	}
	if _, err := transferWithKey(ctx, h, key, v1.DesktopStrictControl{Owner: "agent", ControlToken: "t2", ExpectedEpoch: 2}); err == nil {
		t.Fatal("handback without manual grant")
	}
	manual, err := transferWithKey(ctx, h, key, claim)
	if err != nil || manual.Token != "t3" {
		t.Fatalf("signed reclaim: %+v %v", manual, err)
	}
	if _, err := h.Screenshot(ctx, manual.Token); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Refresh(ctx); err == nil {
		t.Fatal("accepted older listing")
	}
	if _, err := h.Screenshot(ctx, manual.Token); err == nil {
		t.Fatal("continued after invalid listing")
	}
}

func TestStrictExplicitRejectionAndFailedClose(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	req := strictRequest("isolated")
	c := desktopScript(t, desktopStep{route: strictList, reply: strictOffer(req)}, desktopStep{
		route: strictOpen, body: req, status: 409, reply: v1.Error{Code: v1.CodeCapabilityUnavailable, Message: "withdrawn"},
	})
	var api *APIError
	if _, _, err := c.OpenStrictDesktop(ctx, "m", req); !errors.As(err, &api) || api.Status != 409 || !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Fatalf("lost creation refusal: %v", err)
	}
	pub, key := desktopOperator(t)
	claim := v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1}
	h, _ := openScript(t, req, desktopStep{route: strictControl, body: claim, authorize: pub, status: 403, reply: v1.Error{Code: "denied", Message: "denied"}},
		frameStep(t, "t1", "o2"), desktopStep{route: strictClose, failure: io.ErrUnexpectedEOF})
	if _, err := transferWithKey(ctx, h, key, claim); !errors.As(err, &api) || api.Status != 403 || errors.Is(err, ErrDesktopOutcomeUnknown) {
		t.Fatalf("lost transfer refusal: %v", err)
	}
	if _, err := h.Screenshot(ctx, "t1"); err != nil {
		t.Fatal(err)
	}
	err := h.Close(ctx)
	requireUnknown(t, err)
	if !errors.Is(err, io.ErrUnexpectedEOF) || h.Close(ctx) == nil {
		t.Fatalf("lost close failure: %v", err)
	}
}

func TestStrictUnknownTransferOnlyInspectsState(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	req := strictRequest("isolated")
	s := strictSession(req)
	listed := s
	listed.Control.Token = ""
	d := strictOffer(req)
	d.Desktops = []v1.DesktopSession{listed}
	pub, key := desktopOperator(t)
	takeover := v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1}
	c := desktopScript(t,
		desktopStep{route: strictList, reply: strictOffer(req)}, desktopStep{route: strictOpen, body: req, status: 201, reply: s},
		desktopStep{route: strictControl, body: takeover, authorize: pub, failure: io.ErrUnexpectedEOF},
		desktopStep{route: strictList, reply: d},
	)
	h, _, err := c.OpenStrictDesktop(ctx, "m", req)
	if err != nil {
		t.Fatal(err)
	}
	_, err = transferWithKey(ctx, h, key, takeover)
	requireUnknown(t, err)
	current, err := h.Refresh(ctx)
	if err != nil || current.ControlEpoch != 1 || current.Control.Token != "" {
		t.Fatalf("inspect after lost response: %+v, %v", current, err)
	}
	_, err = transferWithKey(ctx, h, key, takeover)
	requireUnknown(t, err)
	_, err = h.Screenshot(ctx, "t1")
	requireUnknown(t, err)
}

func TestStrictRefreshRejectsReplacedSession(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	req := strictRequest("read_only")
	s := strictSession(req)
	d := strictOffer(req)
	d.Desktops = []v1.DesktopSession{s}
	replacement := s
	replacement.ExpiresAt = time.Now().Add(5 * time.Minute).UTC().Format(time.RFC3339)
	changed := strictOffer(req)
	changed.Desktops = []v1.DesktopSession{replacement}
	c := desktopScript(t,
		desktopStep{route: strictList, reply: strictOffer(req)}, desktopStep{route: strictOpen, body: req, status: 201, reply: s},
		desktopStep{route: strictList, failure: io.ErrUnexpectedEOF}, desktopStep{route: strictList, reply: d},
		desktopStep{route: strictSnapshot, reply: windowSnapshot("", false)}, desktopStep{route: strictList, reply: changed},
	)
	h, _, err := c.OpenStrictDesktop(ctx, "m", req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Refresh(ctx); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("lost read failure: %v", err)
	}
	if _, err := h.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Snapshot(ctx, "", v1.DesktopElementQuery{}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Refresh(ctx); err == nil || h.Close(ctx) == nil {
		t.Fatal("accepted or deleted an unconfirmed replacement")
	}
}

func TestStrictRefreshChecksPrivateDisplayMapping(t *testing.T) {
	t.Parallel()
	req := strictRequest("isolated")
	s := strictSession(req)
	display := v1.DesktopDisplay{ID: s.DisplayID, Width: s.Width, Height: s.Height, X: -320, DPI: 96, ScaleFactor: 1}
	s.Displays = []v1.DesktopDisplay{display}
	listing := func(displays ...v1.DesktopDisplay) desktopStep {
		listed := s
		listed.Control.Token, listed.Displays = "", displays
		d := strictOffer(req)
		d.Desktops = []v1.DesktopSession{listed}
		return desktopStep{route: strictList, reply: d}
	}
	for name, change := range map[string]func(*v1.DesktopDisplay){
		"x":     func(d *v1.DesktopDisplay) { d.X++ },
		"y":     func(d *v1.DesktopDisplay) { d.Y-- },
		"dpi":   func(d *v1.DesktopDisplay) { d.DPI *= 2 },
		"scale": func(d *v1.DesktopDisplay) { d.ScaleFactor *= 2 },
	} {
		t.Run(name, func(t *testing.T) {
			changed := display
			change(&changed)
			renamed := display
			renamed.Name = "renamed"
			partial := display
			partial.DPI, partial.ScaleFactor = 0, 0
			other := changed
			other.ID = "other"
			c := desktopScript(t,
				desktopStep{route: strictList, reply: strictOffer(req)}, desktopStep{route: strictOpen, body: req, status: 201, reply: s},
				listing(other, renamed), listing(), listing(partial), listing(changed),
			)
			h, created, err := c.OpenStrictDesktop(t.Context(), "m", req)
			if err != nil {
				t.Fatal(err)
			}
			created.Displays[0] = changed
			for range 3 {
				if _, err := h.Refresh(t.Context()); err != nil {
					t.Fatalf("consistent or omitted mapping rejected: %v", err)
				}
			}
			if got, err := h.Refresh(t.Context()); err == nil || got.ID != "" {
				t.Fatalf("accepted changed display %s: %v", name, err)
			}
			if _, err := h.Screenshot(t.Context(), "t1"); err == nil {
				t.Fatal("unconfirmed desktop still usable")
			}
		})
	}
}
