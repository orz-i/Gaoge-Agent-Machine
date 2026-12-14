package v1_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func managedRequest() v1.DesktopStrictCreate {
	return v1.DesktopStrictCreate{Width: 800, Height: 600, Require: v1.DesktopProfile{
		Target: "managed", InputPolicy: "isolated", AppID: "gam.fixture.editor", Observations: []string{"screenshot"},
		Actions: []v1.DesktopActionSpec{{Kind: "click", CoordSpace: "frame", Button: "left"}, {Kind: "type"}},
	}}
}

func interactiveRequest(policy string) v1.DesktopStrictCreate {
	p := v1.DesktopProfile{Target: "interactive", InputPolicy: policy, Observations: []string{"windows", "tree"}, Actions: []v1.DesktopActionSpec{}}
	switch policy {
	case "shared":
		p.Observations = []string{"screenshot"}
		p.Actions = []v1.DesktopActionSpec{{Kind: "type"}, {Kind: "key", Key: "enter"}}
	case "targeted":
		p.Actions = []v1.DesktopActionSpec{{Kind: "invoke", Mode: "accessibility"}, {Kind: "set_value", Mode: "accessibility"}}
	}
	return v1.DesktopStrictCreate{DisplayID: "d1", Require: p}
}

func offer(profiles ...v1.DesktopProfile) v1.DesktopDiscovery {
	d := v1.DesktopDiscovery{Desktops: []v1.DesktopSession{}, Capabilities: profiles}
	for _, p := range profiles {
		if p.Target == "interactive" {
			d.Displays = []v1.DesktopDisplay{{ID: "d1", Width: 800, Height: 600, ScaleFactor: 2}}
		}
	}
	return d
}

func initialSession(p v1.DesktopProfile) v1.DesktopSession {
	s := v1.DesktopSession{
		ComputerSession: v1.ComputerSession{ID: "s", MachineID: "m", Kind: "desktop", ExpiresAt: "2026-12-14T10:30:00Z"},
		Bound:           &p, DisplayID: "d1", Width: 800, Height: 600,
	}
	if p.InputPolicy == "read_only" {
		s.Control.Mode = "read_only"
	} else {
		s.Control = v1.DesktopControl{Mode: "agent", Token: "t1"}
		s.ControlOwner, s.ControlEpoch, s.ObservationNeeded = "agent", 1, true
	}
	return s
}

var sessionTime = time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)

func TestDesktopNegotiationFourPolicies(t *testing.T) {
	t.Parallel()
	for _, req := range []v1.DesktopStrictCreate{managedRequest(), interactiveRequest("shared"), interactiveRequest("targeted"), interactiveRequest("read_only")} {
		t.Run(req.Require.InputPolicy, func(t *testing.T) {
			d := offer(req.Require)
			s := initialSession(req.Require)
			if err := d.ValidateBound(req, s); err != nil {
				t.Fatal(err)
			}
			data, err := v1.EncodeDesktopJSON(s)
			if err != nil {
				t.Fatal(err)
			}
			var got v1.DesktopSession
			if err := v1.DecodeDesktopJSON(data, &got); err != nil {
				t.Fatal(err)
			}
			if err := req.ValidateSession(got, "m", sessionTime); err != nil {
				t.Fatal(err)
			}
			d.Desktops = []v1.DesktopSession{s}
			if s.Control.Token != "" && d.Validate() == nil {
				t.Fatal("accepted negotiated list with write token")
			}
			d.Desktops[0].Control.Token = ""
			if err := d.Validate(); err != nil {
				t.Fatal(err)
			}
			if req.Require.InputPolicy == "read_only" {
				for _, field := range []string{`"controlOwner":""`, `"controlEpoch":0`, `"observationNeeded":false`} {
					body := `{` + field + `,` + string(data[1:])
					if err := v1.DecodeDesktopJSON([]byte(body), &got); err == nil {
						t.Errorf("accepted read-only control field %s", field)
					}
				}
			}
		})
	}
}

func TestDesktopRejectsMalformedRequirementsBeforeMatching(t *testing.T) {
	t.Parallel()
	d := offer(managedRequest().Require)
	for _, mutate := range []func(*v1.DesktopStrictCreate){
		func(r *v1.DesktopStrictCreate) { r.Width = 0 },
		func(r *v1.DesktopStrictCreate) { r.Height = 199 },
		func(r *v1.DesktopStrictCreate) { r.Width = 1921 },
		func(r *v1.DesktopStrictCreate) { r.Height = 1081 },
		func(r *v1.DesktopStrictCreate) { r.DisplayID = "d1" },
		func(r *v1.DesktopStrictCreate) { r.Require.Target = "Managed" },
		func(r *v1.DesktopStrictCreate) { r.Require.AppID = "../../path" },
		func(r *v1.DesktopStrictCreate) { r.Require.InputPolicy = "" },
		func(r *v1.DesktopStrictCreate) { r.Require.Observations = []string{"tree"} },
		func(r *v1.DesktopStrictCreate) { r.Require.Observations = []string{"video"} },
		func(r *v1.DesktopStrictCreate) { r.Require.Actions = []v1.DesktopActionSpec{} },
		func(r *v1.DesktopStrictCreate) { r.Require.Actions[0].CoordSpace = "screen" },
		func(r *v1.DesktopStrictCreate) { r.Require.Actions[0].Button = "" },
		func(r *v1.DesktopStrictCreate) { r.Require.Actions[1].Mode = "input" },
		func(r *v1.DesktopStrictCreate) { r.Require.Actions[1].Key = "enter" },
		func(r *v1.DesktopStrictCreate) { r.Require.Actions[1].Kind = "hotkey" },
		func(r *v1.DesktopStrictCreate) {
			r.Require.Actions[1] = v1.DesktopActionSpec{Kind: "key", Key: "ctrl+x"}
		},
	} {
		req := managedRequest()
		mutate(&req)
		if err := d.Match(req); err == nil || errors.Is(err, v1.ErrCapabilityUnavailable) {
			t.Errorf("expected request error for %+v, got %v", req, err)
		}
		if _, err := v1.EncodeDesktopJSON(req); err == nil {
			t.Errorf("encoded malformed request %+v", req)
		}
	}
}

func TestDesktopOneCandidateExactArgumentsAndAllowlist(t *testing.T) {
	t.Parallel()
	req := managedRequest()
	first, second := managedRequest().Require, managedRequest().Require
	first.Actions, second.Actions = first.Actions[:1], second.Actions[1:]
	if err := offer(first, second).Match(req); !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Fatalf("combined two candidates: %v", err)
	}
	full := managedRequest().Require
	full.Actions = append(full.Actions, v1.DesktopActionSpec{Kind: "key", Key: "enter"})
	if !full.Covers(req.Require) || req.Require.Covers(full) {
		t.Fatal("candidate coverage must be directional")
	}
	if err := req.ValidateBound(initialSession(full)); err == nil {
		t.Fatal("overbroad binding accepted")
	}
	reordered := managedRequest().Require
	slices.Reverse(reordered.Actions)
	if err := req.ValidateBound(initialSession(reordered)); err != nil {
		t.Fatal(err)
	}
	d := offer(full, interactiveRequest("shared").Require)
	for _, mutate := range []func(*v1.DesktopStrictCreate){
		func(r *v1.DesktopStrictCreate) { r.Require.AppID = "gam.fixture.Editor" },
		func(r *v1.DesktopStrictCreate) { r.Require.Observations = append(r.Require.Observations, "windows") },
		func(r *v1.DesktopStrictCreate) { r.Require.Actions[0].Button = "right" },
		func(r *v1.DesktopStrictCreate) { r.Require.Actions[0] = v1.DesktopActionSpec{Kind: "key", Key: "tab"} },
		func(r *v1.DesktopStrictCreate) {
			r.Require.Actions[1] = v1.DesktopActionSpec{Kind: "invoke", Mode: "accessibility"}
		},
		func(r *v1.DesktopStrictCreate) { r.Require.InputPolicy = "shared" },
	} {
		r := managedRequest()
		mutate(&r)
		if err := d.Match(r); !errors.Is(err, v1.ErrCapabilityUnavailable) {
			t.Errorf("expected capability_unavailable for %+v, got %v", r, err)
		}
	}
	var unsupported v1.DesktopStrictCreate
	if err := json.Unmarshal([]byte(unavailableJSON), &unsupported); err != nil {
		t.Fatal(err)
	}
	if err := d.Match(unsupported); !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Fatalf("interactive + isolated should yield 409, got %v", err)
	}
	if offer(unsupported.Require).Validate() == nil {
		t.Fatal("advertised unsupported combination")
	}
}

func TestDesktopDisplayIdentityAndGeometry(t *testing.T) {
	t.Parallel()
	r := interactiveRequest("shared")
	d := offer(r.Require)
	for _, bad := range []string{"", " ", "d1\r\n", "d1,d2"} {
		r.DisplayID = bad
		if r.Validate() == nil {
			t.Errorf("accepted display %q", bad)
		}
	}
	r.DisplayID = "d2"
	if err := d.Match(r); !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Fatalf("unexpected display fallback: %v", err)
	}
	r.DisplayID = "d1"
	s := initialSession(r.Require)
	s.Displays = slices.Clone(d.Displays)
	if err := d.ValidateBound(r, s); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*v1.DesktopSession){
		func(s *v1.DesktopSession) { s.DisplayID = "d2" },
		func(s *v1.DesktopSession) { s.Displays[0].X-- },
		func(s *v1.DesktopSession) { s.Displays[0].ScaleFactor = 1 },
		func(s *v1.DesktopSession) { s.Displays[0].Width++ },
		func(s *v1.DesktopSession) { s.Displays[0].Height++; s.Height++ },
		func(s *v1.DesktopSession) { s.Displays = append(s.Displays, s.Displays[0]) },
	} {
		got := s
		got.Displays = slices.Clone(s.Displays)
		mutate(&got)
		if err := d.ValidateBound(r, got); err == nil {
			t.Errorf("accepted changed binding %+v", got)
		}
	}
}

func TestDesktopSessionIdentityAndLeaseFaults(t *testing.T) {
	t.Parallel()
	r := managedRequest()
	for _, mutate := range []func(*v1.DesktopSession){
		func(s *v1.DesktopSession) { s.ID = "../session" },
		func(s *v1.DesktopSession) { s.MachineID = "other" },
		func(s *v1.DesktopSession) { s.Kind = "browser" },
		func(s *v1.DesktopSession) { s.ExpiresAt = sessionTime.Format(time.RFC3339) },
		func(s *v1.DesktopSession) { s.ExpiresAt = "" },
		func(s *v1.DesktopSession) { s.Bound = nil },
		func(s *v1.DesktopSession) { s.Bound.AppID += "2" },
		func(s *v1.DesktopSession) { s.Bound.Actions = s.Bound.Actions[:1] },
		func(s *v1.DesktopSession) { s.Width++ },
		func(s *v1.DesktopSession) { s.DisplayID = "" },
		func(s *v1.DesktopSession) { s.DesktopLocked = true },
		func(s *v1.DesktopSession) { s.Control.Mode = "manual" },
		func(s *v1.DesktopSession) { s.Control.Token = "" },
		func(s *v1.DesktopSession) { s.ControlOwner = "manual" },
		func(s *v1.DesktopSession) { s.ControlEpoch++ },
		func(s *v1.DesktopSession) { s.ObservationNeeded = false },
	} {
		s := initialSession(managedRequest().Require)
		mutate(&s)
		if err := r.ValidateSession(s, "m", sessionTime); err == nil {
			t.Errorf("accepted invalid initial session %+v", s)
		}
	}
	ro := interactiveRequest("read_only")
	s := initialSession(ro.Require)
	s.Control.Token = "leak"
	if ro.ValidateSession(s, "m", sessionTime) == nil {
		t.Fatal("read-only session got a write token")
	}
	s.Control.Token = ""
	data, err := v1.EncodeDesktopJSON(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		strings.Replace(string(data), `,"token":""`, "", 1),
		strings.Replace(string(data), `"token":""`, `"token":null`, 1),
		strings.Replace(string(data), `"bound"`, `"Bound"`, 1),
		strings.Replace(string(data), `"control"`, `"control":{},"control"`, 1),
	} {
		if err := v1.DecodeDesktopJSON([]byte(body), &s); err == nil {
			t.Errorf("accepted incomplete response %s", body)
		}
	}
}
