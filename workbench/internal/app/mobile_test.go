package app

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
)

const (
	mobileMachineID = "android-1"
	mobileRootPath  = "/v1/machines/" + mobileMachineID + "/mobiles"
	mobileListRoute = "GET " + mobileRootPath + "?include=capabilities"
	mobileOpenRoute = "POST " + mobileRootPath + "/strict"
	mobileShotRoute = "GET " + mobileRootPath + "/ms1/screenshot"
	mobileSnapRoute = "GET " + mobileRootPath + "/ms1/snapshot"
	mobileCtrlRoute = "POST " + mobileRootPath + "/ms1/control"
	mobileActRoute  = "POST " + mobileRootPath + "/ms1/actions"
	mobileDelRoute  = "DELETE " + mobileRootPath + "/ms1"
	mobileAgentTok  = "mobile-agent-secret"
	mobileManualTok = "mobile-manual-secret"
	mobileObsSecret = "mobile-obs-secret"
)

type mobileHarness struct {
	*Controller
	states chan Snapshot
	calls  atomic.Int32
}

func mobileFixture(t *testing.T, steps ...desktopStep) *mobileHarness {
	t.Helper()
	h := &mobileHarness{states: make(chan Snapshot, 128)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/management/protocol":
			encodeFixture(t, w, v1.OperationProtocol{OperationRevision: v1.OperationWireRevision})
		case "/v1/management/status":
			http.NotFound(w, r)
		case "/v1/machines":
			encodeFixture(t, w, []v1.Machine{
				{ID: mobileMachineID, Backend: "android", State: v1.Running, Terminal: true},
				{ID: "local-1", Backend: "local", State: v1.Running},
			})
		default:
			i := int(h.calls.Add(1)) - 1
			route := r.Method + " " + r.RequestURI
			if i >= len(steps) || steps[i].route != route {
				t.Errorf("unexpected mobile exchange %d: %s", i, route)
				http.NotFound(w, r)
				return
			}
			steps[i].serve(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	h.Controller = NewController(t.Context(), func(s Snapshot) { h.states <- s })
	h.interval = time.Hour
	t.Cleanup(func() {
		h.Close()
		h.WaitMobile()
		if got := int(h.calls.Load()); got != len(steps) {
			t.Errorf("mobile calls = %d, want %d", got, len(steps))
		}
	})
	profile, err := NewProfile("test", srv.URL, desktopSecret)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Connect(profile); err != nil {
		t.Fatal(err)
	}
	waitSnapshot(t, h.states, func(s Snapshot) bool { return len(s.Machines) == 2 })
	if controllerSnapshot(t, h.Controller).SelectedMachine != mobileMachineID {
		h.SelectMachine(mobileMachineID)
		waitSnapshot(t, h.states, func(s Snapshot) bool { return s.SelectedMachine == mobileMachineID })
	}
	return h
}

func (h *mobileHarness) cmd(t *testing.T, kind string) MobileCommand {
	t.Helper()
	s := controllerSnapshot(t, h.Controller)
	return MobileCommand{Target: s.Target(), Generation: s.Mobile.Generation, FrameVersion: s.Mobile.FrameVersion, Kind: kind}
}

func (h *mobileHarness) run(t *testing.T, cmd MobileCommand, sig string, secrets ...string) MobileState {
	t.Helper()
	if err := h.ManageMobile(cmd, sig); err != nil {
		t.Fatalf("%s: %v", cmd.Kind, err)
	}
	return h.waitDone(t, cmd, append(secrets, sig)...)
}

func (h *mobileHarness) sendInput(t *testing.T, input MobileInput, secrets ...string) MobileState {
	t.Helper()
	cmd := h.cmd(t, "action")
	if err := h.ApplyMobile(cmd, input); err != nil {
		t.Fatalf("apply %s: %v", input.Kind, err)
	}
	return h.waitDone(t, cmd, secrets...)
}

func (h *mobileHarness) waitDone(t *testing.T, cmd MobileCommand, secrets ...string) MobileState {
	t.Helper()
	snap := waitSnapshot(t, h.states, func(s Snapshot) bool {
		return s.Target() == cmd.Target && s.Mobile.Generation > cmd.Generation && !s.Mobile.Action.Busy
	})
	data, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range append([]string{mobileAgentTok, mobileManualTok, mobileObsSecret, desktopSecret, "pw-secret"}, secrets...) {
		if secret != "" && bytes.Contains(data, []byte(secret)) {
			t.Fatalf("secret %q leaked into mobile snapshot", secret)
		}
	}
	return snap.Mobile
}

func sampleMobilePNG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sampleMobileProfile(targeted bool) v1.MobileProfile {
	if targeted {
		return v1.MobileProfile{
			Target:          v1.MobileTargetInteractive,
			InputPolicy:     v1.MobilePolicyTargeted,
			PrivilegeTier:   v1.MobilePrivilegeAppSandbox,
			AllowedPackages: []string{"com.example.app"},
			Observations:    []string{v1.MobileObservationWindows, v1.MobileObservationTree},
			Actions:         []v1.MobileActionSpec{{Kind: "invoke", Mode: "accessibility"}},
		}
	}
	return v1.MobileProfile{
		Target:          v1.MobileTargetInteractive,
		InputPolicy:     v1.MobilePolicyShared,
		PrivilegeTier:   v1.MobilePrivilegeRoot,
		AllowedPackages: []string{"com.example.app"},
		Observations:    []string{v1.MobileObservationScreenshot, v1.MobileObservationWindows, v1.MobileObservationTree},
		Actions: []v1.MobileActionSpec{
			{Kind: "tap", CoordSpace: "frame"},
			{Kind: "long_press", CoordSpace: "frame"},
			{Kind: "swipe", CoordSpace: "frame"},
			{Kind: "key", Key: "back"},
			{Kind: "type", TextChannel: v1.MobileTextChannelAccessibility},
			{Kind: "settings_put", Namespace: v1.MobileSettingsNamespaceGlobal},
		},
	}
}

func sampleMobileSession(p v1.MobileProfile, owner, token string, epoch uint64) v1.MobileSession {
	bound := cloneMobileProfile(p)
	return v1.MobileSession{
		ComputerSession: v1.ComputerSession{
			ID: "ms1", MachineID: mobileMachineID, Kind: "mobile",
			ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		},
		Bound: &bound, DisplayID: "0", Width: 360, Height: 640, Rotation: 0,
		Displays:          []v1.MobileDisplay{{ID: "0", Name: "Main", Primary: true, Width: 360, Height: 640, Rotation: 0}},
		Control:           v1.DesktopControl{Mode: owner, Token: token},
		ControlOwner:      owner,
		ControlEpoch:      epoch,
		ObservationNeeded: true,
	}
}

func sampleMobileDiscovery(p v1.MobileProfile, sessions ...v1.MobileSession) v1.MobileDiscovery {
	if sessions == nil {
		sessions = []v1.MobileSession{}
	}
	return v1.MobileDiscovery{
		Mobiles:      sessions,
		Capabilities: []v1.MobileProfile{cloneMobileProfile(p)},
		Displays:     []v1.MobileDisplay{{ID: "0", Name: "Main", Primary: true, Width: 360, Height: 640, Rotation: 0}},
		Device:       &v1.MobileDeviceInfo{Platform: "android", Model: "Pixel 9", OSVersion: "15", SDKInt: 35, Transport: v1.MobileTransportOnDevice, SerialSuffix: "...9999"},
	}
}

func writeJSONWithDigest(t *testing.T, w http.ResponseWriter, status int, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(raw)))
	w.WriteHeader(status)
	if _, err := w.Write(raw); err != nil {
		t.Fatal(err)
	}
}

func writeMobileShot(t *testing.T, w http.ResponseWriter, seq int, pngBytes []byte) {
	t.Helper()
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set(v1.MobileObservationIDHeader, mobileObsSecret+"-"+strconv.Itoa(seq))
	w.Header().Set(v1.MobileDisplayIDHeader, "0")
	w.Header().Set(v1.MobileWidthHeader, "360")
	w.Header().Set(v1.MobileHeightHeader, "640")
	w.Header().Set(v1.MobileRotationHeader, "0")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write(pngBytes); err != nil {
		t.Fatal(err)
	}
}

func writeMobileError(t *testing.T, w http.ResponseWriter, status int, code string) {
	t.Helper()
	writeJSONWithDigest(t, w, status, v1.Error{Message: "blocked", Code: code})
}

func TestMobileEligibilityRules(t *testing.T) {
	t.Parallel()
	snap := Snapshot{
		Configured:      true,
		SelectedMachine: "a1",
		Machines: []Machine{
			{ID: "a1", Backend: "android", State: "running", Terminal: true},
			{ID: "a2", Backend: "android", State: "running", Terminal: false},
			{ID: "a3", Backend: "android", State: "stopped", Terminal: true},
			{ID: "d1", Backend: "docker", State: "running", Terminal: true},
		},
	}
	if !snap.MobileEligible() {
		t.Fatal("running android machine should be mobile eligible")
	}
	if !MachineEligible(snap.Machines[0]) || ContainerMachine(snap.Machines[0]) {
		t.Fatal("running android with terminal should be workflow-eligible and not a container")
	}
	if MachineEligible(snap.Machines[1]) || MachineEligible(snap.Machines[2]) {
		t.Fatal("android without terminal or stopped should not be workflow-eligible")
	}
	snap.SelectedMachine = "d1"
	if snap.MobileEligible() {
		t.Fatal("docker machine must not be mobile eligible")
	}
}

func TestMobileLifecycleActionsAndSoftErrors(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sigManual, err := client.SignMobileControl(priv, mobileMachineID, "ms1", "manual", 1)
	if err != nil {
		t.Fatal(err)
	}
	sigAgent, err := client.SignMobileControl(priv, mobileMachineID, "ms1", "agent", 2)
	if err != nil {
		t.Fatal(err)
	}
	p := sampleMobileProfile(false)
	pngBytes := sampleMobilePNG(t, 360, 640)
	var seenActions []string
	var shotStep int
	actionOK := func(w http.ResponseWriter, r *http.Request) {
		var act v1.MobileStrictAction
		if err := json.NewDecoder(r.Body).Decode(&act); err != nil {
			t.Error(err)
		}
		seenActions = append(seenActions, act.Kind)
		method := "input"
		if act.Kind == "settings_put" {
			method = "system"
		}
		writeJSONWithDigest(t, w, http.StatusOK, v1.MobileActionResult{
			OK: true, Method: method, Delivery: v1.DesktopDeliveryUnverified, Retry: new(false),
			ControlOwner: "manual", ControlEpoch: 2, ObservationNeeded: true,
			DisplayID: "0", ActivePackage: "com.example.app", Width: 360, Height: 640, Rotation: 0,
		})
	}
	shotStepFn := func(w http.ResponseWriter, _ *http.Request) {
		shotStep++
		writeMobileShot(t, w, shotStep, pngBytes)
	}
	created := sampleMobileSession(p, "agent", mobileAgentTok, 1)
	listed := created
	listed.Control = v1.DesktopControl{Mode: "manual"}
	listed.ControlOwner = "manual"
	listed.ControlEpoch = 2
	listed.ObservationNeeded = false
	h := mobileFixture(t,
		desktopStep{route: mobileListRoute, serve: func(w http.ResponseWriter, _ *http.Request) { writeJSONWithDigest(t, w, 200, sampleMobileDiscovery(p)) }},
		desktopStep{route: mobileListRoute, serve: func(w http.ResponseWriter, _ *http.Request) { writeJSONWithDigest(t, w, 200, sampleMobileDiscovery(p)) }},
		desktopStep{route: mobileOpenRoute, serve: func(w http.ResponseWriter, _ *http.Request) { writeJSONWithDigest(t, w, 201, created) }},
		desktopStep{route: mobileCtrlRoute, serve: func(w http.ResponseWriter, _ *http.Request) {
			writeJSONWithDigest(t, w, 200, v1.DesktopControlResult{ID: "ms1", Mode: "manual", ControlOwner: "manual", ControlEpoch: 2, Token: mobileManualTok, ObservationNeeded: true})
		}},
		desktopStep{route: mobileShotRoute, serve: shotStepFn},
		desktopStep{route: mobileActRoute, serve: actionOK}, // tap
		desktopStep{route: mobileShotRoute, serve: shotStepFn},
		desktopStep{route: mobileActRoute, serve: actionOK}, // swipe
		desktopStep{route: mobileShotRoute, serve: shotStepFn},
		desktopStep{route: mobileActRoute, serve: actionOK}, // long_press
		desktopStep{route: mobileShotRoute, serve: shotStepFn},
		desktopStep{route: mobileActRoute, serve: actionOK}, // key
		desktopStep{route: mobileShotRoute, serve: shotStepFn},
		desktopStep{route: mobileActRoute, serve: actionOK}, // type
		desktopStep{route: mobileShotRoute, serve: shotStepFn},
		desktopStep{route: mobileActRoute, serve: actionOK}, // settings_put
		desktopStep{route: mobileShotRoute, serve: func(w http.ResponseWriter, _ *http.Request) { writeMobileError(t, w, 409, v1.CodeSecureWindowBlocked) }},
		desktopStep{route: mobileShotRoute, serve: func(w http.ResponseWriter, _ *http.Request) { writeMobileError(t, w, 409, v1.CodeOrientationChanged) }},
		desktopStep{route: mobileShotRoute, serve: func(w http.ResponseWriter, _ *http.Request) { writeMobileError(t, w, 409, v1.CodeMobileLocked) }},
		desktopStep{route: mobileListRoute, serve: func(w http.ResponseWriter, _ *http.Request) {
			writeJSONWithDigest(t, w, 200, sampleMobileDiscovery(p, listed))
		}},
		desktopStep{route: mobileCtrlRoute, serve: func(w http.ResponseWriter, _ *http.Request) {
			writeJSONWithDigest(t, w, 200, v1.DesktopControlResult{ID: "ms1", Mode: "agent", ControlOwner: "agent", ControlEpoch: 3, Token: "agent-3", ObservationNeeded: true})
		}},
		desktopStep{route: mobileDelRoute, serve: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }},
	)
	st := h.run(t, h.cmd(t, "discover"), "")
	if !st.Loaded || st.Device == nil || st.Device.Model != "Pixel 9" {
		t.Fatalf("discover failed: %+v", st)
	}
	openCmd := h.cmd(t, "open")
	openCmd.DisplayID = "0"
	st = h.run(t, openCmd, "")
	if st.Active.ID != "ms1" || st.Device == nil || !st.IsPrivileged() {
		t.Fatalf("open should retain device and privileged tier: %+v", st)
	}
	st = h.run(t, h.cmd(t, "manual"), sigManual)
	if st.Active.Owner != "manual" || st.Active.Epoch != 2 {
		t.Fatalf("manual transfer failed: %+v", st.Active)
	}
	inputs := []MobileInput{
		{Kind: "tap", Pixel: &image.Point{X: 10, Y: 20}},
		{Kind: "swipe", Pixel: &image.Point{X: 10, Y: 200}, EndPixel: &image.Point{X: 10, Y: 50}, DurationMS: 300},
		{Kind: "long_press", Pixel: &image.Point{X: 30, Y: 40}, DurationMS: 600},
		{Kind: "key", Key: "back"},
		{Kind: "type", TextChannel: v1.MobileTextChannelAccessibility, Text: "hello"},
		{Kind: "settings_put", Namespace: v1.MobileSettingsNamespaceGlobal, SettingKey: "stay_on", SettingValue: "1"},
	}
	for _, in := range inputs {
		shotSt := h.run(t, h.cmd(t, "screenshot"), "")
		if shotSt.NeedsRefresh {
			t.Fatalf("screenshot before %s failed: %+v", in.Kind, shotSt.Action)
		}
		actSt := h.sendInput(t, in, "hello")
		if actSt.NeedsRefresh {
			t.Fatalf("action %s failed: %+v", in.Kind, actSt.Action)
		}
	}
	if len(seenActions) != len(inputs) || shotStep != len(inputs) {
		t.Fatalf("seenActions=%v shotStep=%d", seenActions, shotStep)
	}
	if st = h.run(t, h.cmd(t, "screenshot"), ""); !st.SecureBlocked || st.Frame != nil || st.NeedsRefresh {
		t.Fatalf("expected SecureBlocked without NeedsRefresh: %+v", st)
	}
	if st = h.run(t, h.cmd(t, "screenshot"), ""); !st.OrientationChanged || st.NeedsRefresh {
		t.Fatalf("expected OrientationChanged: %+v", st)
	}
	if st = h.run(t, h.cmd(t, "screenshot"), ""); !st.Active.Locked {
		t.Fatalf("expected Locked: %+v", st.Active)
	}
	if st = h.run(t, h.cmd(t, "refresh"), ""); st.Active.Locked || st.SecureBlocked || st.OrientationChanged {
		t.Fatalf("refresh should clear soft flags: %+v", st)
	}
	if st = h.run(t, h.cmd(t, "agent"), sigAgent, "agent-3"); st.Active.Owner != "agent" || st.Active.Epoch != 3 {
		t.Fatalf("agent transfer failed: %+v", st.Active)
	}
	if st = h.run(t, h.cmd(t, "close"), ""); st.Active.ID != "" {
		t.Fatalf("close did not clear active session: %+v", st)
	}
}

func TestMobileTargetedTreeRedactionInvokeAndOutcomeUnknown(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	sigManual, err := client.SignMobileControl(priv, mobileMachineID, "ms1", "manual", 1)
	if err != nil {
		t.Fatal(err)
	}
	sigManual2, err := client.SignMobileControl(priv, mobileMachineID, "ms1", "manual", 2)
	if err != nil {
		t.Fatal(err)
	}
	p := sampleMobileProfile(true)
	win := v1.MobileWindow{ID: "w1", Title: "Login", PackageName: "com.example.app", DisplayID: "0", Active: true, Bounds: v1.DesktopRect{Width: 360, Height: 640}}
	created := sampleMobileSession(p, "agent", mobileAgentTok, 1)
	h := mobileFixture(t,
		desktopStep{route: mobileListRoute, serve: func(w http.ResponseWriter, _ *http.Request) { writeJSONWithDigest(t, w, 200, sampleMobileDiscovery(p)) }},
		desktopStep{route: mobileListRoute, serve: func(w http.ResponseWriter, _ *http.Request) { writeJSONWithDigest(t, w, 200, sampleMobileDiscovery(p)) }},
		desktopStep{route: mobileOpenRoute, serve: func(w http.ResponseWriter, _ *http.Request) { writeJSONWithDigest(t, w, 201, created) }},
		desktopStep{route: mobileCtrlRoute, serve: func(w http.ResponseWriter, _ *http.Request) {
			writeJSONWithDigest(t, w, 200, v1.DesktopControlResult{ID: "ms1", Mode: "manual", ControlOwner: "manual", ControlEpoch: 2, Token: mobileManualTok, ObservationNeeded: true})
		}},
		desktopStep{route: mobileSnapRoute, serve: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set(v1.MobileObservationIDHeader, mobileObsSecret+"-w")
			writeJSONWithDigest(t, w, 200, v1.MobileSnapshot{
				ObservationID: mobileObsSecret + "-w", ControlOwner: "manual", ControlEpoch: 2, DisplayID: "0", Width: 360, Height: 640,
				ActivePackage: "com.example.app", ActiveWindow: &win,
				Displays: []v1.MobileDisplay{{ID: "0", Name: "Main", Primary: true, Width: 360, Height: 640}},
				Windows:  []v1.MobileWindow{win},
			})
		}},
		desktopStep{route: mobileSnapRoute + "?includeTree=true&maxDepth=12&maxElements=300&windowId=w1", serve: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set(v1.MobileObservationIDHeader, mobileObsSecret+"-t")
			writeJSONWithDigest(t, w, 200, v1.MobileSnapshot{
				ObservationID: mobileObsSecret + "-t", ControlOwner: "manual", ControlEpoch: 2, DisplayID: "0", Width: 360, Height: 640,
				ActivePackage: "com.example.app", ActiveWindow: &win,
				Displays:         []v1.MobileDisplay{{ID: "0", Name: "Main", Primary: true, Width: 360, Height: 640}},
				Windows:          []v1.MobileWindow{win},
				ElementsWindowID: "w1",
				Elements: []v1.MobileUIElement{
					{DesktopUIElement: v1.DesktopUIElement{Ref: "e1", WindowID: "w1", Role: "textfield", Name: "pw-secret", Password: true, Bounds: v1.DesktopRect{Width: 100, Height: 20}}, ContentDesc: "pw-secret"},
					{DesktopUIElement: v1.DesktopUIElement{Ref: "e2", WindowID: "w1", Role: "button", Name: "Sign In", Enabled: true, Actions: []string{"invoke"}, Bounds: v1.DesktopRect{Width: 100, Height: 20}}},
				},
			})
		}},
		desktopStep{route: mobileActRoute, serve: func(w http.ResponseWriter, _ *http.Request) {
			writeJSONWithDigest(t, w, 200, v1.MobileActionResult{OK: true, Method: "accessibility", Delivery: v1.DesktopDeliveryVerified, Retry: new(false), ControlOwner: "manual", ControlEpoch: 2, ObservationNeeded: true, DisplayID: "0", ActivePackage: "com.example.app", Width: 360, Height: 640})
		}},
		desktopStep{route: mobileCtrlRoute, serve: func(w http.ResponseWriter, _ *http.Request) {
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Fatal("no hijacker")
			}
			conn, _, err := hj.Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			if err := conn.Close(); err != nil {
				t.Error(err)
			}
		}},
	)
	h.run(t, h.cmd(t, "discover"), "")
	openCmd := h.cmd(t, "open")
	openCmd.DisplayID = "0"
	h.run(t, openCmd, "")
	h.run(t, h.cmd(t, "manual"), sigManual)
	winSt := h.run(t, h.cmd(t, "windows"), "")
	if winSt.NeedsRefresh || len(winSt.Windows) != 1 {
		t.Fatalf("windows failed: %+v", winSt)
	}
	treeCmd := h.cmd(t, "tree")
	treeCmd.WindowID = "w1"
	st := h.run(t, treeCmd, "")
	if len(st.Elements) != 2 || st.Elements[0].Name != "" || st.Elements[0].ContentDesc != "" || st.Elements[1].Name != "Sign In" || !st.Elements[1].Clickable {
		t.Fatalf("unexpected tree elements: %+v", st.Elements)
	}
	st = h.sendInput(t, MobileInput{Kind: "invoke", WindowID: "w1", Ref: "e2"})
	if st.Action.Details != v1.DesktopDeliveryVerified {
		t.Fatalf("expected verified invoke, got %+v", st.Action)
	}
	st = h.run(t, h.cmd(t, "manual"), sigManual2)
	if !st.NeedsRefresh || st.HasLease {
		t.Fatalf("expected outcome_unknown to mark NeedsRefresh and drop lease: %+v", st)
	}
}
