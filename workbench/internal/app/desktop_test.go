package app

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

const (
	desktopPath       = "/v1/machines/m-1/desktops"
	desktopList       = "GET " + desktopPath + "?include=capabilities"
	desktopCreate     = "POST " + desktopPath + "/strict"
	desktopScreenshot = "GET " + desktopPath + "/sid/screenshot"
	desktopSnapshot   = "GET " + desktopPath + "/sid/snapshot"
	desktopControl    = "POST " + desktopPath + "/sid/control"
	desktopAction     = "POST " + desktopPath + "/sid/actions"
	desktopClose      = "DELETE " + desktopPath + "/sid"
	desktopSecret     = "fixture-bearer"
	desktopAgent      = "fixture-agent-token"
	desktopManual     = "fixture-manual-token"
)

// A syntactically valid placeholder for a signature supplied externally. The
// HTTP fixture checks transport and request scope, not cryptographic authority.
var fixtureApproval = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{42}, 64))

type desktopStep struct {
	route string
	serve http.HandlerFunc
}

type desktopHarness struct {
	*Controller
	states  chan Snapshot
	calls   atomic.Int32
	offline atomic.Bool
}

func desktopFixture(t *testing.T, steps ...desktopStep) *desktopHarness {
	t.Helper()
	f := &desktopHarness{states: make(chan Snapshot, 128)}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+desktopSecret {
			t.Error("missing profile authentication")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/management/protocol":
			encodeFixture(t, w, v1.OperationProtocol{OperationRevision: v1.OperationWireRevision})
		case "/v1/management/status":
			http.NotFound(w, r)
		case "/v1/machines":
			if f.offline.Load() {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			encodeFixture(t, w, []v1.Machine{{ID: "m-1", State: v1.Running}, {ID: "m-2", State: v1.Running, Desktop: true}})
		default:
			i := int(f.calls.Add(1)) - 1
			route := r.Method + " " + r.RequestURI
			if i >= len(steps) || steps[i].route != route {
				t.Errorf("unexpected desktop exchange %d: %s", i, route)
				http.NotFound(w, r)
				return
			}
			if route != desktopControl && r.Header.Get("X-Desktop-Control-Authorization") != "" {
				t.Error("approval escaped control request")
			}
			steps[i].serve(w, r)
		}
	}))
	t.Cleanup(server.Close)
	f.Controller = NewController(t.Context(), func(s Snapshot) { f.states <- s })
	f.interval = time.Hour
	t.Cleanup(func() {
		f.Close()
		f.WaitDesktop()
		if calls := f.calls.Load(); int(calls) != len(steps) {
			t.Errorf("desktop calls = %d, want %d", calls, len(steps))
		}
	})
	profile, err := NewProfile("test", server.URL, desktopSecret)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Connect(profile); err != nil {
		t.Fatal(err)
	}
	waitSnapshot(t, f.states, func(s Snapshot) bool { return len(s.Machines) == 2 })
	return f
}

func (f *desktopHarness) command(t *testing.T, kind string) DesktopCommand {
	t.Helper()
	s := controllerSnapshot(t, f.Controller)
	return DesktopCommand{Target: s.Target(), Generation: s.Desktop.Generation, Kind: kind}
}

func (f *desktopHarness) send(t *testing.T, cmd DesktopCommand, signature string) DesktopState {
	t.Helper()
	if err := f.ManageDesktop(cmd, signature); err != nil {
		t.Fatalf("%s: %v", cmd.Kind, err)
	}
	snapshot := waitSnapshot(t, f.states, func(s Snapshot) bool {
		return s.Target() == cmd.Target && s.Desktop.Generation > cmd.Generation && !s.Desktop.Action.Busy
	})
	assertNoDesktopSecrets(t, snapshot)
	return snapshot.Desktop
}

func assertNoDesktopSecrets(t *testing.T, snapshot Snapshot) {
	t.Helper()
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{desktopAgent, desktopSecret, desktopManual, fixtureApproval, "private-field", "observation-secret"} {
		if bytes.Contains(data, []byte(secret)) {
			t.Fatal("sensitive desktop field in published snapshot")
		}
	}
}

func (f *desktopHarness) apply(t *testing.T, kind string) DesktopState {
	t.Helper()
	return f.send(t, f.command(t, kind), "")
}

func (f *desktopHarness) reject(t *testing.T, kind, signature string) {
	t.Helper()
	if f.ManageDesktop(f.command(t, kind), signature) == nil {
		t.Fatalf("accepted invalid %s", kind)
	}
}

func desktopJSON(t *testing.T, route string, status int, v any) desktopStep {
	t.Helper()
	return desktopStep{route, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(v1.DesktopControlTokenHeader) != "" {
			t.Error("unexpected control credential")
		}
		w.WriteHeader(status)
		if v != nil {
			encodeFixture(t, w, v)
		}
	}}
}

func desktopBinding(policy string) (v1.DesktopDiscovery, v1.DesktopSession) {
	p := v1.DesktopProfile{Target: "interactive", InputPolicy: policy, Observations: []string{"windows", "tree", "screenshot"}, Actions: []v1.DesktopActionSpec{}}
	s := v1.DesktopSession{
		ComputerSession: v1.ComputerSession{ID: "sid", MachineID: "m-1", Kind: "desktop", ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)},
		Bound:           &p, Width: 800, Height: 600, DisplayID: "right", Control: v1.DesktopControl{Mode: "read_only"}, ActiveWindow: "private-field",
	}
	d := v1.DesktopDiscovery{Desktops: []v1.DesktopSession{}}
	if policy == "isolated" {
		p.Target, p.AppID, p.Observations = "managed", "org.example.editor", []string{"screenshot"}
		p.Actions = []v1.DesktopActionSpec{{Kind: "click", Button: "left", CoordSpace: "frame"}, {Kind: "key", Key: "enter"}}
		s.Control = v1.DesktopControl{Mode: "agent", Token: desktopAgent}
		s.ControlOwner, s.ControlEpoch, s.ObservationNeeded = "agent", 1, true
	} else {
		d.Displays = []v1.DesktopDisplay{{ID: "left", Width: 600, Height: 400}, {ID: "right", Name: desktopSecret, X: 600, Width: 800, Height: 600}}
	}
	d.Capabilities = []v1.DesktopProfile{p}
	return d, s
}

func desktopOpening(t *testing.T, d v1.DesktopDiscovery, s v1.DesktopSession) []desktopStep {
	t.Helper()
	list := desktopJSON(t, desktopList, 200, d)
	return []desktopStep{list, list, {desktopCreate, func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || v1.VerifyDesktopContentDigest(body, r.Header.Values(v1.ContentDigestHeader)) != nil {
			t.Error("missing desktop creation digest")
		}
		var request v1.DesktopStrictCreate
		if json.Unmarshal(body, &request) != nil || d.Match(request) != nil || !reflect.DeepEqual(request.Require, *s.Bound) {
			t.Error("did not request the exact selected profile")
		}
		if s.Bound.Target == "interactive" && request.DisplayID != s.DisplayID || s.Bound.Target == "managed" && (request.Width != 800 || request.Height != 600) {
			t.Error("wrong desktop geometry")
		}
		w.WriteHeader(http.StatusCreated)
		encodeFixture(t, w, s)
	}}}
}

func TestDesktopLegacyAndListedSessionsAreNotAuthority(t *testing.T) {
	d, s := desktopBinding("isolated")
	s.Control.Token = ""
	d.Desktops = append(d.Desktops, s)
	legacy := `{"desktops":[{"id":"old","machine_id":"m-2","kind":"desktop","expires_at":"legacy","control":{"mode":"agent","token":"private-field"}}]}`
	f := desktopFixture(t,
		desktopJSON(t, strings.Replace(desktopList, "m-1", "m-2", 1), 200, json.RawMessage(legacy)),
		desktopJSON(t, desktopList, 200, d),
	)
	f.reject(t, "discover", "")
	f.SelectMachine("m-2")
	f.reject(t, "open", "")
	if f.calls.Load() != 0 {
		t.Fatal("implicit desktop request")
	}
	legacyState := f.apply(t, "discover")
	if legacyState.Loaded || len(legacyState.Capabilities)+len(legacyState.Sessions) != 0 {
		t.Fatal("incompatible legacy discovery response was accepted")
	}
	f.reject(t, "open", "")
	f.SelectMachine("m-1")
	state := f.apply(t, "discover")
	if len(state.Sessions) != 1 || state.Sessions[0].Epoch != 1 || !state.Sessions[0].NeedsObservation || state.HasLease || state.CanTransfer("manual") {
		t.Fatal("listed control state not isolated from local handle")
	}
	f.reject(t, "manual", fixtureApproval)
	f.reject(t, "close", "")
	f.reject(t, "screenshot", "")
	old := f.command(t, "open")
	f.SelectMachine("m-2")
	f.SelectMachine("m-1")
	if f.ManageDesktop(old, "") == nil {
		t.Fatal("stale selection accepted")
	}
}

func TestDesktopReadOnlyRequiresDisplayAndListedWindow(t *testing.T) {
	d, s := desktopBinding("read_only")
	list := v1.DesktopSnapshot{
		Displays: d.Displays, DisplayID: s.DisplayID, Width: s.Width, Height: s.Height,
		Windows: []v1.DesktopWindow{{ID: "win:1", Title: "编辑器 " + desktopSecret, ProcessName: "Editor", PID: 24}},
	}
	tree := list
	tree.ElementsWindowID = "win:1"
	tree.Elements = []v1.DesktopUIElement{
		{WindowID: "win:1", Ref: "a", Role: "input", Password: true, Name: "private-field"},
		{WindowID: "win:1", Ref: "b", Role: "button", Name: "保存", Value: "private-field"},
	}
	treeRoute := desktopSnapshot + "?includeTree=true&windowId=win%3A1"
	refreshed := d
	refreshed.Desktops = []v1.DesktopSession{s}
	steps := append(desktopOpening(t, d, s),
		desktopJSON(t, desktopSnapshot, 200, list), desktopJSON(t, treeRoute, 200, tree),
		desktopJSON(t, treeRoute, 403, v1.Error{Code: desktopSecret, Message: "private-field"}),
		desktopJSON(t, desktopList, 200, refreshed),
		desktopJSON(t, desktopClose, 204, nil),
	)
	f := desktopFixture(t, steps...)
	f.SelectMachine("m-1")
	offer := f.apply(t, "discover")
	if len(offer.Displays) != 2 {
		t.Fatal("missing displays")
	}
	offer.Capabilities[0].Observations[0] = "wrong"
	offer.Displays[1].ID = "wrong"
	f.reject(t, "open", "")
	cmd := f.command(t, "open")
	cmd.DisplayID = "right"
	active := f.send(t, cmd, "")
	if !active.CanObserve() || active.HasLease || active.Active.DisplayID != "right" || active.CanTransfer("manual") {
		t.Fatal("invalid read-only state")
	}
	f.reject(t, "manual", fixtureApproval)
	f.reject(t, "agent", fixtureApproval)
	read := f.command(t, "tree")
	read.WindowID = "win:1"
	if f.ManageDesktop(read, "") == nil {
		t.Fatal("tree allowed before list")
	}
	if windows := f.apply(t, "windows").Windows; len(windows) != 1 || !strings.Contains(windows[0].Title, "编辑器") {
		t.Fatal("window list missing")
	}
	if f.ManageDesktop(read, "") == nil {
		t.Fatal("accepted stale generation")
	}
	for i := range 2 {
		read = f.command(t, "tree")
		read.WindowID = "win:1"
		observed := f.send(t, read, "")
		if i == 0 && (len(observed.Elements) != 2 || !strings.Contains(observed.Elements[1], "保存")) {
			t.Error("tree did not present safe controls")
		}
		if i == 1 && (!observed.NeedsRefresh || observed.Action.Details != "HTTP 403" || len(observed.Windows)+len(observed.Elements) > 0) {
			t.Error("failed tree retained stale observations")
		}
	}
	f.reject(t, "screenshot", "")
	f.apply(t, "refresh")
	if closed := f.apply(t, "close"); closed.Active.ID != "" || closed.Action.Error != "" {
		t.Fatal("close did not clear active state")
	}
}

func desktopFrame(t *testing.T, wantToken string) desktopStep {
	t.Helper()
	return numberedFrame(t, wantToken, "observation-secret-"+wantToken)
}

func numberedFrame(t *testing.T, wantToken, id string) desktopStep {
	t.Helper()
	return desktopStep{desktopScreenshot, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(v1.DesktopControlTokenHeader) != wantToken {
			t.Error("wrong observation credential")
		}
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set(v1.DesktopDisplayIDHeader, "right")
		w.Header().Set(v1.DesktopObservationIDHeader, id)
		if err := png.Encode(w, image.NewRGBA(image.Rect(0, 0, 800, 600))); err != nil {
			t.Error(err)
		}
	}}
}

func transferStep(t *testing.T, owner string, epoch uint64, token string) desktopStep {
	t.Helper()
	return desktopStep{desktopControl, func(w http.ResponseWriter, r *http.Request) {
		var request v1.DesktopStrictControl
		if r.Header.Get("X-Desktop-Control-Authorization") != fixtureApproval || json.NewDecoder(r.Body).Decode(&request) != nil || request.Owner != owner || request.ExpectedEpoch != epoch {
			t.Error("wrong signed transfer")
		}
		if owner == "manual" && request.ControlToken != "" || owner == "agent" && request.ControlToken != desktopManual {
			t.Error("wrong handback credential")
		}
		encodeFixture(t, w, v1.DesktopControlResult{ID: "sid", ControlOwner: owner, Mode: owner, Token: token, ControlEpoch: epoch + 1, ObservationNeeded: true})
	}}
}

func TestDesktopExternalApprovalAndLossOfLease(t *testing.T) {
	d, s := desktopBinding("isolated")
	steps := desktopOpening(t, d, s)
	s.Control, s.ControlOwner, s.ControlEpoch = v1.DesktopControl{Mode: "manual"}, "manual", 4
	d.Desktops = []v1.DesktopSession{s}
	steps = append(steps,
		desktopFrame(t, desktopAgent), transferStep(t, "manual", 1, desktopManual), desktopFrame(t, desktopManual),
		transferStep(t, "agent", 2, "next-token"), desktopJSON(t, desktopList, 200, d), transferStep(t, "manual", 4, "reclaimed-token"),
		desktopJSON(t, desktopClose, 204, nil),
	)
	f := desktopFixture(t, steps...)
	f.SelectMachine("m-1")
	f.apply(t, "discover")
	f.apply(t, "open")
	f.reject(t, "manual", "")
	f.reject(t, "agent", fixtureApproval)
	f.reject(t, "windows", "")
	frame := f.apply(t, "screenshot")
	if frame.Frame == nil || frame.Frame.Bounds().Dx() != 800 || frame.Active.NeedsObservation {
		t.Fatal("missing verified frame")
	}
	manual := f.send(t, f.command(t, "manual"), fixtureApproval)
	if manual.Active.Owner != "manual" || manual.Active.Epoch != 2 || manual.Frame != nil || !manual.CanTransfer("agent") {
		t.Fatal("invalid takeover state")
	}
	if f.apply(t, "screenshot").Frame == nil {
		t.Fatal("manual observation missing")
	}
	f.HideDesktop()
	if controllerSnapshot(t, f.Controller).Desktop.Frame != nil {
		t.Fatal("preview survived navigation")
	}
	f.send(t, f.command(t, "agent"), fixtureApproval)
	changed := f.apply(t, "refresh")
	if changed.Active.Epoch != 4 || changed.HasLease || changed.CanObserve() || !changed.CanTransfer("manual") {
		t.Fatal("adopted a lease from redacted listing")
	}
	f.reject(t, "agent", fixtureApproval)
	f.reject(t, "screenshot", "")
	if reclaimed := f.send(t, f.command(t, "manual"), fixtureApproval); !reclaimed.CanObserve() || reclaimed.Active.Epoch != 5 {
		t.Fatal("explicit reclaim failed")
	}
	f.Disconnect()
	if got := controllerSnapshot(t, f.Controller); got.Desktop.Active.ID != "" || got.Desktop.HasLease {
		t.Fatal("disconnect retained desktop state")
	}
}

func TestDesktopMutationUnknownNeverReplays(t *testing.T) {
	for _, kind := range []string{"open", "manual", "close"} {
		t.Run(kind, func(t *testing.T) {
			d, s := desktopBinding("isolated")
			steps := desktopOpening(t, d, s)
			if kind == "open" {
				steps = steps[:2]
			}
			route := map[string]string{"open": desktopCreate, "manual": desktopControl, "close": desktopClose}[kind]
			steps = append(steps, desktopJSON(t, route, 503, v1.Error{Code: v1.CodeOutcomeUnknown, Message: fixtureApproval, Retry: new(false)}))
			if kind == "manual" {
				s.Control.Token = ""
				d.Desktops = []v1.DesktopSession{s}
				steps = append(steps, desktopJSON(t, desktopList, 200, d))
			}
			f := desktopFixture(t, steps...)
			f.SelectMachine("m-1")
			f.apply(t, "discover")
			if kind != "open" {
				f.apply(t, "open")
			}
			got := f.send(t, f.command(t, kind), fixtureApproval)
			if !strings.Contains(got.Action.Message, "未确认") || got.CanObserve() {
				t.Fatalf("unsafe outcome: %+v", got.Action)
			}
			f.reject(t, kind, fixtureApproval)
			if kind == "manual" {
				if same := f.apply(t, "refresh"); !same.NeedsRefresh || same.HasLease || same.CanTransfer("manual") {
					t.Fatal("same epoch restored unknown control")
				}
				f.reject(t, "close", "")
				f.Disconnect()
			}
		})
	}
}

func TestDesktopLateReadAndLifecycleCleanup(t *testing.T) {
	for _, event := range []string{"hide", "selection", "window", "disconnect"} {
		t.Run(event, func(t *testing.T) {
			d, s := desktopBinding("isolated")
			started, cancelled := make(chan struct{}), make(chan struct{})
			read := desktopStep{desktopScreenshot, func(w http.ResponseWriter, r *http.Request) {
				close(started)
				select {
				case <-r.Context().Done():
					close(cancelled)
				case <-time.After(5 * time.Second):
					t.Error("observation was not cancelled")
				}
			}}
			steps := append(desktopOpening(t, d, s), read, desktopJSON(t, desktopClose, 204, nil))
			f := desktopFixture(t, steps...)
			f.SelectMachine("m-1")
			f.apply(t, "discover")
			f.apply(t, "open")
			cmd := f.command(t, "screenshot")
			if err := f.ManageDesktop(cmd, ""); err != nil {
				t.Fatal(err)
			}
			await(t, started)
			f.reject(t, "screenshot", "")
			switch event {
			case "hide":
				f.HideDesktop()
			case "selection":
				f.SelectMachine("m-2")
				f.SelectMachine("m-1")
			case "window":
				f.Close()
			case "disconnect":
				f.Disconnect()
			}
			await(t, cancelled)
			f.WaitDesktop()
			state := controllerSnapshot(t, f.Controller).Desktop
			if state.Action.Busy || state.Frame != nil || state.Action.Error != "" {
				t.Fatal("late read changed the desktop view")
			}
			if event == "hide" {
				if !state.CanObserve() || f.calls.Load() != 4 {
					t.Fatal("navigation closed the active application")
				}
				f.apply(t, "close")
			} else if state.Active.ID != "" || state.HasLease || f.calls.Load() != 5 {
				t.Fatal("obsolete handle was retained or not closed exactly once")
			}
		})
	}
}

func TestDesktopInterruptedRefreshRechecksBeforeCleanup(t *testing.T) {
	for _, target := range []string{"original", "replacement"} {
		t.Run(target, func(t *testing.T) {
			steps, listing := manualBinding(t)
			started := make(chan struct{})
			pending := desktopStep{desktopList, func(w http.ResponseWriter, r *http.Request) {
				close(started)
				select {
				case <-r.Context().Done():
				case <-time.After(3 * time.Second):
					t.Error("selection did not cancel the pending refresh")
				}
			}}
			if target == "replacement" {
				listing.Desktops[0].ExpiresAt = time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
			}
			steps = append(steps, pending, desktopJSON(t, desktopList, 200, listing))
			if target == "original" {
				steps = append(steps, desktopJSON(t, desktopClose, 204, nil))
			}
			f := desktopFixture(t, steps...)
			f.openManual(t)
			if err := f.ManageDesktop(f.command(t, "refresh"), ""); err != nil {
				t.Fatal(err)
			}
			await(t, started)
			f.SelectMachine("m-2")
			f.WaitDesktop()
			s := controllerSnapshot(t, f.Controller)
			if s.SelectedMachine != "m-2" || s.Desktop.Active.ID != "" || s.Desktop.HasLease {
				t.Fatal("cleanup changed the active selection or lease")
			}
		})
	}
}

func TestDesktopDisplayRemappedBetweenSelectionAndCreation(t *testing.T) {
	d, s := desktopBinding("read_only")
	initial, _ := desktopBinding("read_only")
	initial.Displays[1].X = -800
	steps := desktopOpening(t, d, s)
	steps[0] = desktopJSON(t, desktopList, 200, initial)
	f := desktopFixture(t, append(steps, desktopJSON(t, desktopClose, 204, nil))...)
	f.SelectMachine("m-1")
	f.apply(t, "discover")
	cmd := f.command(t, "open")
	cmd.DisplayID = "right"
	if state := f.send(t, cmd, ""); state.Active.ID != "" || state.Action.Error == "" || state.CanObserve() {
		t.Fatal("accepted a remapped screen")
	}
	f.reject(t, "open", "")
}

func TestDesktopUnverifiedCreationCannotBeDeleted(t *testing.T) {
	d, s := desktopBinding("isolated")
	list := desktopJSON(t, desktopList, 200, d)
	s.Bound = nil
	f := desktopFixture(t, list, list, desktopJSON(t, desktopCreate, 201, s))
	f.SelectMachine("m-1")
	f.apply(t, "discover")
	got := f.apply(t, "open")
	if !strings.Contains(got.Action.Message, "未确认") || got.HasLease || got.Active.ID != "" {
		t.Fatal("missing bound accepted or not classified unknown")
	}
	f.reject(t, "close", "")
	f.Disconnect()
}

func TestDesktopFailedMachinePollDropsPreviewAndPreservesApplication(t *testing.T) {
	d, s := desktopBinding("isolated")
	steps := desktopOpening(t, d, s)
	s.Control.Token = ""
	d.Desktops = []v1.DesktopSession{s}
	f := desktopFixture(t, append(steps, desktopFrame(t, desktopAgent), desktopJSON(t, desktopList, 200, d), desktopJSON(t, desktopClose, 204, nil))...)
	f.SelectMachine("m-1")
	f.apply(t, "discover")
	f.apply(t, "open")
	if f.apply(t, "screenshot").Frame == nil {
		t.Fatal("expected a preview before temporary outage")
	}
	f.offline.Store(true)
	f.Refresh()
	lost := waitSnapshot(t, f.states, func(s Snapshot) bool { return s.MachineError != "" })
	if lost.Desktop.Frame != nil || lost.Desktop.CanObserve() || !lost.Desktop.NeedsRefresh {
		t.Fatal("outage retained preview or allowed observations")
	}
	f.offline.Store(false)
	f.Refresh()
	waitSnapshot(t, f.states, func(s Snapshot) bool { return s.DesktopEligible() })
	f.reject(t, "manual", fixtureApproval)
	if current := f.apply(t, "refresh"); !current.CanObserve() || current.Frame != nil {
		t.Fatal("failed to resume verified session after outage")
	}
	f.apply(t, "close")
}
