package client

import (
	"bytes"
	"errors"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/desktopauth"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/mobileauth"
)

const (
	mobileTestRoot     = "/v1/machines/m/mobiles"
	mobileTestList     = "GET " + mobileTestRoot + "?include=capabilities"
	mobileTestOpen     = "POST " + mobileTestRoot + "/strict"
	mobileTestShot     = "GET " + mobileTestRoot + "/ms1/screenshot"
	mobileTestSnapshot = "GET " + mobileTestRoot + "/ms1/snapshot"
	mobileTestAction   = "POST " + mobileTestRoot + "/ms1/actions"
	mobileTestControl  = "POST " + mobileTestRoot + "/ms1/control"
	mobileTestClose    = "DELETE " + mobileTestRoot + "/ms1"
)

func mobileTestRequest(readOnly bool) v1.MobileStrictCreate {
	profile := v1.MobileProfile{
		Target:          v1.MobileTargetInteractive,
		InputPolicy:     v1.MobilePolicyShared,
		PrivilegeTier:   v1.MobilePrivilegeADBShell,
		AllowedPackages: []string{"com.example.app"},
		Observations: []string{
			v1.MobileObservationScreenshot,
			v1.MobileObservationWindows,
			v1.MobileObservationTree,
		},
		Actions: []v1.MobileActionSpec{
			{Kind: "tap", CoordSpace: "frame"},
			{Kind: "swipe", CoordSpace: "frame"},
			{Kind: "launch_app"},
		},
	}
	if readOnly {
		profile.InputPolicy = v1.MobilePolicyReadOnly
		profile.AllowedPackages = nil
		profile.Observations = []string{v1.MobileObservationScreenshot, v1.MobileObservationWindows}
		profile.Actions = []v1.MobileActionSpec{}
	}
	return v1.MobileStrictCreate{DisplayID: "0", Require: profile}
}

func mobileTestDisplay(width, height, rotation int) v1.MobileDisplay {
	return v1.MobileDisplay{
		ID:          "0",
		Name:        "Built-in",
		Primary:     true,
		Width:       width,
		Height:      height,
		Rotation:    rotation,
		DPI:         420,
		ScaleFactor: 2.5,
	}
}

func mobileTestDiscovery(req v1.MobileStrictCreate) v1.MobileDiscovery {
	return v1.MobileDiscovery{
		Mobiles:      []v1.MobileSession{},
		Capabilities: []v1.MobileProfile{cloneMobileProfile(req.Require)},
		Displays:     []v1.MobileDisplay{mobileTestDisplay(360, 640, 0)},
		Device: &v1.MobileDeviceInfo{
			Platform:     "android",
			Model:        "Pixel 9",
			OSVersion:    "15",
			SDKInt:       35,
			Transport:    "usb",
			SerialSuffix: "42AB",
		},
	}
}

func mobileTestSession(id string, req v1.MobileStrictCreate, redacted bool) v1.MobileSession {
	bound := cloneMobileProfile(req.Require)
	s := v1.MobileSession{
		ComputerSession: v1.ComputerSession{
			ID:        id,
			MachineID: "m",
			Kind:      "mobile",
			ExpiresAt: time.Now().Add(20 * time.Minute).UTC().Format(time.RFC3339),
		},
		Bound:     &bound,
		DisplayID: "0",
		Displays:  []v1.MobileDisplay{mobileTestDisplay(360, 640, 0)},
		Width:     360,
		Height:    640,
		Rotation:  0,
	}
	if req.Require.InputPolicy == v1.MobilePolicyReadOnly {
		s.Control = v1.DesktopControl{Mode: v1.MobilePolicyReadOnly}
		return s
	}
	token := "mt1"
	if redacted {
		token = ""
	}
	s.Control = v1.DesktopControl{Mode: "agent", Token: token}
	s.ControlOwner = "agent"
	s.ControlEpoch = 1
	s.ObservationNeeded = !redacted
	return s
}

func TestStrictMobileSessionClonesSharedChannels(t *testing.T) {
	req := mobileTestRequest(false)
	req.Require.Target = v1.MobileTargetManaged
	session := mobileTestSession("ms-shared", req, false)
	session.SharedChannels = []string{v1.MobileSharedChannelAudio, v1.MobileSharedChannelClipboard}
	h := &StrictMobile{state: &mobileState{session: session}}
	returned := h.Session()
	returned.SharedChannels[0] = "changed"
	if h.Session().SharedChannels[0] != v1.MobileSharedChannelAudio {
		t.Fatal("Session() leaked mutable shared channel slice")
	}
}

func TestSignMobileControl(t *testing.T) {
	t.Parallel()
	public, private := desktopOperator(t)
	signature, err := SignMobileControl(private, "m", "ms1", "manual", 4)
	if err != nil {
		t.Fatal(err)
	}
	if err := desktopauth.VerifyControlWithDomain(mobileauth.ControlDomain, public, "m", "ms1", "manual", 4, []string{signature}); err != nil {
		t.Fatal(err)
	}
}

func TestStrictMobileRefresh(t *testing.T) {
	t.Parallel()
	req := mobileTestRequest(false)
	rotated := mobileTestDisplay(640, 360, 90)
	updated := mobileTestSession("ms1", req, true)
	updated.ControlOwner = "manual"
	updated.ControlEpoch = 2
	updated.Control.Mode = "manual"
	updated.Rotation = 90
	updated.Width = 640
	updated.Height = 360
	updated.Displays = []v1.MobileDisplay{rotated}
	updatedDisc := mobileTestDiscovery(req)
	updatedDisc.Displays = []v1.MobileDisplay{rotated}
	updatedDisc.Mobiles = []v1.MobileSession{updated}

	regressed := updated
	regressed.ControlEpoch = 1
	regressedDisc := updatedDisc
	regressedDisc.Mobiles = []v1.MobileSession{regressed}

	emptyDisc := updatedDisc
	emptyDisc.Mobiles = []v1.MobileSession{}

	steps := append(openMobileStep(t, req),
		mobileServerStep{route: mobileTestList, handle: func(w http.ResponseWriter, _ *http.Request) {
			writeDesktopResponse(t, w, http.StatusOK, []byte(wireJSON(t, updatedDisc)))
		}},
		mobileServerStep{route: mobileTestList, handle: func(w http.ResponseWriter, _ *http.Request) {
			writeDesktopResponse(t, w, http.StatusOK, []byte(wireJSON(t, regressedDisc)))
		}},
		mobileServerStep{route: mobileTestList, handle: func(w http.ResponseWriter, _ *http.Request) {
			writeDesktopResponse(t, w, http.StatusOK, []byte(wireJSON(t, emptyDisc)))
		}},
		mobileServerStep{route: mobileTestList, handle: func(w http.ResponseWriter, _ *http.Request) {
			writeDesktopResponse(t, w, http.StatusOK, []byte(wireJSON(t, updatedDisc)))
		}},
	)
	c := newScriptedMobileClient(t, steps...)
	h, _, err := c.OpenStrictMobile(t.Context(), "m", req)
	if err != nil {
		t.Fatal(err)
	}
	h.state.uncertain = true
	got, err := h.Refresh(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got.ControlEpoch != 2 || got.ControlOwner != "manual" || got.Rotation != 90 {
		t.Fatalf("unexpected refreshed session: %+v", got)
	}
	if h.state.session.Control.Token != "" || h.state.uncertain {
		t.Fatal("epoch advance did not clear stale token and uncertain flag")
	}
	if _, err := h.Refresh(t.Context()); err == nil {
		t.Fatal("expected epoch regression to fail refresh")
	}
	if _, err := h.Snapshot(t.Context(), "", v1.DesktopElementQuery{}); err == nil {
		t.Fatal("expected refreshErr to block subsequent observation")
	}
	if _, err := h.Refresh(t.Context()); err == nil {
		t.Fatal("expected missing session to fail refresh")
	}
	if _, err := h.Refresh(t.Context()); err != nil {
		t.Fatalf("expected valid refresh to recover: %v", err)
	}
}

func mobileTestPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, width, height))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func writeMobileFrame(t *testing.T, w http.ResponseWriter, obsID string, width, height, rotation int, data []byte, extra func(http.Header)) {
	t.Helper()
	h := w.Header()
	h.Set("Content-Type", "image/png")
	if obsID != "" {
		h.Set(v1.MobileObservationIDHeader, obsID)
	}
	h.Set(v1.MobileDisplayIDHeader, "0")
	h.Set(v1.MobileWidthHeader, strconv.Itoa(width))
	h.Set(v1.MobileHeightHeader, strconv.Itoa(height))
	h.Set(v1.MobileRotationHeader, strconv.Itoa(rotation))
	h.Set(v1.MobileDPIHeader, "420")
	h.Set(v1.MobileScaleFactorHeader, "2.5")
	if extra != nil {
		extra(h)
	}
	writeDesktopResponse(t, w, http.StatusOK, data)
}

func newMobileTestSnapshot(obsID, owner string, epoch uint64, width, height, rotation int, windowID string, includeTree bool) v1.MobileSnapshot {
	win := v1.MobileWindow{
		ID:           "w1",
		Title:        "Example",
		PackageName:  "com.example.app",
		ActivityName: ".MainActivity",
		DisplayID:    "0",
		Active:       true,
		Focused:      true,
		Bounds:       v1.DesktopRect{Width: width, Height: height},
	}
	snap := v1.MobileSnapshot{
		ObservationID: obsID,
		ControlOwner:  owner,
		ControlEpoch:  epoch,
		DisplayID:     "0",
		Displays:      []v1.MobileDisplay{mobileTestDisplay(width, height, rotation)},
		Width:         width,
		Height:        height,
		Rotation:      rotation,
		ActivePackage: "com.example.app",
		ActiveWindow:  &win,
		Windows:       []v1.MobileWindow{win},
	}
	if includeTree {
		snap.ElementsWindowID = windowID
		snap.Elements = []v1.MobileUIElement{
			{
				DesktopUIElement: v1.DesktopUIElement{
					Ref:      "e1",
					WindowID: windowID,
					Role:     "button",
					Name:     "Continue",
					Enabled:  true,
					Actions:  []string{"invoke"},
					Bounds:   v1.DesktopRect{X: 20, Y: 40, Width: 120, Height: 48},
				},
				ContentDesc: "Continue button",
			},
		}
	}
	return snap
}

func mobileActionReceipt(method, owner string, epoch uint64, width, height, rotation int, pkg string) v1.MobileActionResult {
	return v1.MobileActionResult{
		OK:                true,
		Method:            method,
		Delivery:          v1.DesktopDeliveryVerified,
		Retry:             new(false),
		ControlOwner:      owner,
		ControlEpoch:      epoch,
		ObservationNeeded: true,
		DisplayID:         "0",
		ActivePackage:     pkg,
		Width:             width,
		Height:            height,
		Rotation:          rotation,
	}
}

func readBody(t *testing.T, r *http.Request) []byte {
	t.Helper()
	if r.Body == nil {
		return nil
	}
	data, err := io.ReadAll(r.Body)
	if err = errors.Join(err, r.Body.Close()); err != nil {
		t.Error(err)
	}
	return data
}

type mobileServerStep struct {
	route  string
	handle func(http.ResponseWriter, *http.Request)
}

func newMobileTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer bearer" || r.ProtoMajor != 1 || !r.Close {
			t.Errorf("expected single-use authenticated HTTP/1 request, got proto=%d close=%v", r.ProtoMajor, r.Close)
		}
		if r.Header.Get("Idempotency-Key") != "" {
			t.Errorf("unexpected Idempotency-Key on %s %s", r.Method, r.RequestURI)
		}
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	c, err := New(server.URL, "bearer")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.Close)
	return c
}

func newScriptedMobileClient(t *testing.T, steps ...mobileServerStep) *Client {
	t.Helper()
	var mu sync.Mutex
	index := 0
	t.Cleanup(func() {
		mu.Lock()
		got := index
		mu.Unlock()
		if got != len(steps) {
			t.Errorf("dispatched %d requests, want exactly %d", got, len(steps))
		}
	})
	return newMobileTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		route := r.Method + " " + r.RequestURI
		mu.Lock()
		i := index
		index++
		mu.Unlock()
		if i >= len(steps) || steps[i].route != route {
			t.Errorf("unexpected request #%d: %s", i+1, route)
			http.Error(w, "unexpected request", http.StatusTeapot)
			return
		}
		steps[i].handle(w, r)
	})
}

func openMobileStep(t *testing.T, req v1.MobileStrictCreate) []mobileServerStep {
	t.Helper()
	discovery := []byte(wireJSON(t, mobileTestDiscovery(req)))
	wantBody := wireJSON(t, req)
	created := []byte(wireJSON(t, mobileTestSession("ms1", req, false)))
	return []mobileServerStep{
		{
			route: mobileTestList,
			handle: func(w http.ResponseWriter, _ *http.Request) {
				writeDesktopResponse(t, w, http.StatusOK, discovery)
			},
		},
		{
			route: mobileTestOpen,
			handle: func(w http.ResponseWriter, r *http.Request) {
				body := readBody(t, r)
				if string(body) != wantBody {
					t.Errorf("strict open body = %s, want %s", body, wantBody)
				}
				if err := v1.VerifyMobileContentDigest(body, r.Header.Values(v1.ContentDigestHeader)); err != nil {
					t.Errorf("invalid Content-Digest: %v", err)
				}
				writeDesktopResponse(t, w, http.StatusCreated, created)
			},
		},
	}
}

func openScriptedMobile(t *testing.T, req v1.MobileStrictCreate, extra ...mobileServerStep) (*StrictMobile, v1.MobileSession) {
	t.Helper()
	c := newScriptedMobileClient(t, append(openMobileStep(t, req), extra...)...)
	h, s, err := c.OpenStrictMobile(t.Context(), "m", req)
	if err != nil {
		t.Fatal(err)
	}
	return h, s
}

func assertMobileTokenHeader(t *testing.T, r *http.Request, want string) {
	t.Helper()
	if len(r.Header.Values(v1.DesktopControlTokenHeader)) != 0 {
		t.Errorf("unexpected %s header on %s", v1.DesktopControlTokenHeader, r.RequestURI)
	}
	var expected []string
	if want != "" {
		expected = []string{want}
	}
	if !slices.Equal(r.Header.Values(v1.MobileControlTokenHeader), expected) {
		t.Errorf("%s = %v, want %v", v1.MobileControlTokenHeader, r.Header.Values(v1.MobileControlTokenHeader), expected)
	}
}

func TestStrictMobileLifecycle(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	req := mobileTestRequest(false)
	portrait := mobileTestPNG(t, 360, 640)
	pub, key := desktopOperator(t)

	tap := v1.MobileStrictAction{
		Kind: "tap", CoordSpace: "frame", X: new(120), Y: new(240),
		ControlToken: "mt1", ExpectedEpoch: 1, ObservationID: "obs-4",
	}
	swipe := v1.MobileStrictAction{
		Kind: "swipe", CoordSpace: "frame",
		StartX: new(180), StartY: new(500), EndX: new(180), EndY: new(120), DurationMS: new(250),
		ControlToken: "mt1", ExpectedEpoch: 1, ObservationID: "obs-5",
	}
	launch := v1.MobileStrictAction{
		Kind: "launch_app", PackageName: "com.example.app",
		ControlToken: "mt1", ExpectedEpoch: 1, ObservationID: "obs-6",
	}
	takeover := v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1}
	handback := v1.DesktopStrictControl{Owner: "agent", ExpectedEpoch: 2, ControlToken: "mt2"}

	winSnap := newMobileTestSnapshot("obs-2", "agent", 1, 360, 640, 0, "", false)
	treeSnap := newMobileTestSnapshot("obs-3", "agent", 1, 360, 640, 0, "w1", true)
	launchSnap := newMobileTestSnapshot("obs-6", "agent", 1, 360, 640, 0, "", false)

	steps := append(
		[]mobileServerStep{{
			route: mobileTestList,
			handle: func(w http.ResponseWriter, _ *http.Request) {
				writeDesktopResponse(t, w, http.StatusOK, []byte(wireJSON(t, mobileTestDiscovery(req))))
			},
		}},
		openMobileStep(t, req)...,
	)
	steps = append(steps,
		mobileServerStep{
			route: mobileTestShot,
			handle: func(w http.ResponseWriter, r *http.Request) {
				assertMobileTokenHeader(t, r, "mt1")
				writeMobileFrame(t, w, "obs-1", 360, 640, 0, portrait, nil)
			},
		},
		mobileServerStep{
			route: mobileTestSnapshot,
			handle: func(w http.ResponseWriter, r *http.Request) {
				assertMobileTokenHeader(t, r, "mt1")
				w.Header().Set(v1.MobileObservationIDHeader, "obs-2")
				writeDesktopResponse(t, w, http.StatusOK, []byte(wireJSON(t, winSnap)))
			},
		},
		mobileServerStep{
			route: mobileTestSnapshot + "?includeTree=true&maxDepth=4&maxElements=20&windowId=w1",
			handle: func(w http.ResponseWriter, r *http.Request) {
				assertMobileTokenHeader(t, r, "mt1")
				w.Header().Set(v1.MobileObservationIDHeader, "obs-3")
				writeDesktopResponse(t, w, http.StatusOK, []byte(wireJSON(t, treeSnap)))
			},
		},
		mobileServerStep{
			route: mobileTestShot,
			handle: func(w http.ResponseWriter, r *http.Request) {
				assertMobileTokenHeader(t, r, "mt1")
				writeMobileFrame(t, w, "obs-4", 360, 640, 0, portrait, nil)
			},
		},
		mobileServerStep{
			route: mobileTestAction,
			handle: func(w http.ResponseWriter, r *http.Request) {
				if len(r.Header.Values(v1.ContentDigestHeader)) != 0 {
					t.Error("unexpected Content-Digest on action")
				}
				if got := string(readBody(t, r)); got != wireJSON(t, tap) {
					t.Errorf("tap body = %s, want %s", got, wireJSON(t, tap))
				}
				writeDesktopResponse(t, w, http.StatusOK, []byte(wireJSON(t, mobileActionReceipt("input", "agent", 1, 360, 640, 0, ""))))
			},
		},
		mobileServerStep{
			route: mobileTestShot,
			handle: func(w http.ResponseWriter, r *http.Request) {
				assertMobileTokenHeader(t, r, "mt1")
				writeMobileFrame(t, w, "obs-5", 360, 640, 0, portrait, nil)
			},
		},
		mobileServerStep{
			route: mobileTestAction,
			handle: func(w http.ResponseWriter, r *http.Request) {
				if got := string(readBody(t, r)); got != wireJSON(t, swipe) {
					t.Errorf("swipe body = %s, want %s", got, wireJSON(t, swipe))
				}
				writeDesktopResponse(t, w, http.StatusOK, []byte(wireJSON(t, mobileActionReceipt("input", "agent", 1, 360, 640, 0, ""))))
			},
		},
		mobileServerStep{
			route: mobileTestSnapshot,
			handle: func(w http.ResponseWriter, r *http.Request) {
				assertMobileTokenHeader(t, r, "mt1")
				w.Header().Set(v1.MobileObservationIDHeader, "obs-6")
				writeDesktopResponse(t, w, http.StatusOK, []byte(wireJSON(t, launchSnap)))
			},
		},
		mobileServerStep{
			route: mobileTestAction,
			handle: func(w http.ResponseWriter, r *http.Request) {
				if got := string(readBody(t, r)); got != wireJSON(t, launch) {
					t.Errorf("launch body = %s, want %s", got, wireJSON(t, launch))
				}
				writeDesktopResponse(t, w, http.StatusOK, []byte(wireJSON(t, mobileActionReceipt("system", "agent", 1, 360, 640, 0, "com.example.app"))))
			},
		},
		mobileServerStep{
			route: mobileTestControl,
			handle: func(w http.ResponseWriter, r *http.Request) {
				if len(r.Header.Values(desktopauth.AuthorizationHeader)) != 0 {
					t.Error("unexpected desktop authorization header on mobile control")
				}
				if got := string(readBody(t, r)); got != wireJSON(t, takeover) {
					t.Errorf("control body = %s, want %s", got, wireJSON(t, takeover))
				}
				if err := desktopauth.VerifyControlWithDomain(mobileauth.ControlDomain, pub, "m", "ms1", "manual", 1, r.Header.Values(mobileauth.AuthorizationHeader)); err != nil {
					t.Errorf("invalid mobile control authorization: %v", err)
				}
				writeDesktopResponse(t, w, http.StatusOK, []byte(wireJSON(t, v1.DesktopControlResult{
					ID: "ms1", Mode: "manual", Token: "mt2", ControlOwner: "manual", ControlEpoch: 2, ObservationNeeded: true,
				})))
			},
		},
		mobileServerStep{
			route: mobileTestShot,
			handle: func(w http.ResponseWriter, r *http.Request) {
				assertMobileTokenHeader(t, r, "mt2")
				writeMobileFrame(t, w, "obs-7", 360, 640, 0, portrait, nil)
			},
		},
		mobileServerStep{
			route: mobileTestControl,
			handle: func(w http.ResponseWriter, r *http.Request) {
				if got := string(readBody(t, r)); got != wireJSON(t, handback) {
					t.Errorf("handback body = %s, want %s", got, wireJSON(t, handback))
				}
				if err := desktopauth.VerifyControlWithDomain(mobileauth.ControlDomain, pub, "m", "ms1", "agent", 2, r.Header.Values(mobileauth.AuthorizationHeader)); err != nil {
					t.Errorf("invalid handback authorization: %v", err)
				}
				writeDesktopResponse(t, w, http.StatusOK, []byte(wireJSON(t, v1.DesktopControlResult{
					ID: "ms1", Mode: "agent", Token: "mt3", ControlOwner: "agent", ControlEpoch: 3, ObservationNeeded: true,
				})))
			},
		},
		mobileServerStep{
			route: mobileTestClose,
			handle: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			},
		},
	)

	c := newScriptedMobileClient(t, steps...)

	disc, err := c.DiscoverMobiles(ctx, "m")
	if err != nil {
		t.Fatal(err)
	}
	if len(disc.Mobiles) != 0 || len(disc.Capabilities) != 1 || disc.Device == nil || disc.Device.Model != "Pixel 9" {
		t.Fatalf("unexpected discovery: %+v", disc)
	}

	h, created, err := c.OpenStrictMobile(ctx, "m", req)
	if err != nil {
		t.Fatal(err)
	}
	if created.ID != "ms1" || created.Control.Token != "mt1" || created.ControlOwner != "agent" || created.ControlEpoch != 1 {
		t.Fatalf("unexpected created session: %+v", created)
	}
	// Mutating the returned session and Session() copy must not affect internal state.
	created.Bound.Actions[0].Kind = "broken"
	redacted := h.Session()
	if redacted.Control.Token != "" || redacted.Bound.Actions[0].Kind != "tap" {
		t.Fatalf("expected redacted cloned session, got %+v", redacted)
	}
	redacted.Displays[0].Width = 999
	if h.Session().Displays[0].Width != 360 {
		t.Fatal("Session() leaked mutable display slice")
	}

	shot, err := h.Screenshot(ctx, "mt1")
	if err != nil {
		t.Fatal(err)
	}
	if shot.ObservationID != "obs-1" || shot.DisplayID != "0" || shot.Width != 360 || shot.Height != 640 || shot.Rotation != 0 || shot.DPI != 420 || shot.ScaleFactor != 2.5 || !bytes.Equal(shot.PNG, portrait) {
		t.Fatalf("unexpected screenshot: %+v", shot)
	}
	if h.Session().ObservationNeeded {
		t.Fatal("expected ObservationNeeded false after screenshot")
	}

	gotWin, err := h.Snapshot(ctx, "mt1", v1.DesktopElementQuery{})
	if err != nil || len(gotWin.Windows) != 1 || len(gotWin.Elements) != 0 || gotWin.ObservationID != "obs-2" {
		t.Fatalf("windows snapshot = %+v, err = %v", gotWin, err)
	}

	gotTree, err := h.Snapshot(ctx, "mt1", v1.DesktopElementQuery{
		IncludeTree: true, WindowID: "w1", MaxDepth: 4, MaxElements: 20,
	})
	if err != nil || !reflect.DeepEqual(gotTree, treeSnap) {
		t.Fatalf("tree snapshot = %+v, err = %v", gotTree, err)
	}

	// Coordinate action after a snapshot (no full frame) must be rejected locally.
	badTap := tap
	badTap.ObservationID = "obs-3"
	if _, err := h.Action(ctx, badTap); err == nil {
		t.Fatal("expected coordinate action without full frame to fail")
	}

	if _, err := h.Screenshot(ctx, "mt1"); err != nil {
		t.Fatal(err)
	}
	// Missing lease/observation fields are never filled in by the SDK.
	for _, mutate := range []func(*v1.MobileStrictAction){
		func(a *v1.MobileStrictAction) { a.ControlToken = "" },
		func(a *v1.MobileStrictAction) { a.ExpectedEpoch = 0 },
		func(a *v1.MobileStrictAction) { a.ObservationID = "" },
	} {
		missing := tap
		mutate(&missing)
		if _, err := h.Action(ctx, missing); err == nil {
			t.Fatal("expected incomplete action to fail locally")
		}
	}
	if res, err := h.Action(ctx, tap); err != nil || res.Method != "input" || !res.OK {
		t.Fatalf("tap = %+v, err = %v", res, err)
	}

	if _, err := h.Screenshot(ctx, "mt1"); err != nil {
		t.Fatal(err)
	}
	if res, err := h.Action(ctx, swipe); err != nil || res.Method != "input" {
		t.Fatalf("swipe = %+v, err = %v", res, err)
	}

	// launch_app is a non-coordinate action and may follow a snapshot observation.
	if _, err := h.Snapshot(ctx, "mt1", v1.DesktopElementQuery{}); err != nil {
		t.Fatal(err)
	}
	if res, err := h.Action(ctx, launch); err != nil || res.Method != "system" || res.ActivePackage != "com.example.app" {
		t.Fatalf("launch_app = %+v, err = %v", res, err)
	}
	if cur := h.Session(); cur.ActivePackage != "com.example.app" || !cur.ObservationNeeded {
		t.Fatalf("unexpected session after launch_app: %+v", cur)
	}
	if _, err := h.Action(ctx, launch); err == nil {
		t.Fatal("expected consumed observation to be rejected")
	}

	if _, err := h.Control(ctx, takeover, ""); err == nil {
		t.Fatal("expected empty control authorization to be rejected")
	}
	sig1, err := mobileauth.SignControl(key, "m", "ms1", "manual", 1)
	if err != nil {
		t.Fatal(err)
	}
	ctrl1, err := h.Control(ctx, takeover, sig1)
	if err != nil || ctrl1.Token != "mt2" || ctrl1.ControlOwner != "manual" || ctrl1.ControlEpoch != 2 {
		t.Fatalf("takeover = %+v, err = %v", ctrl1, err)
	}
	if cur := h.Session(); cur.ControlOwner != "manual" || cur.ControlEpoch != 2 || cur.Control.Token != "" {
		t.Fatalf("unexpected session after takeover: %+v", cur)
	}
	if _, err := h.Screenshot(ctx, "mt1"); err == nil {
		t.Fatal("expected stale token mt1 to be rejected")
	}
	if _, err := h.Screenshot(ctx, "mt2"); err != nil {
		t.Fatal(err)
	}

	sig2, err := mobileauth.SignControl(key, "m", "ms1", "agent", 2)
	if err != nil {
		t.Fatal(err)
	}
	ctrl2, err := h.Control(ctx, handback, sig2)
	if err != nil || ctrl2.Token != "mt3" || ctrl2.ControlOwner != "agent" || ctrl2.ControlEpoch != 3 {
		t.Fatalf("handback = %+v, err = %v", ctrl2, err)
	}

	if err := h.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Screenshot(ctx, "mt3"); err == nil {
		t.Fatal("expected closed session to reject screenshot")
	}
	if err := h.Close(ctx); err == nil {
		t.Fatal("expected second Close to fail")
	}
}

func TestStrictMobileMissingOrMismatchedCapability(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		offer func(v1.MobileStrictCreate) v1.MobileDiscovery
	}{
		{
			name: "empty capabilities",
			offer: func(req v1.MobileStrictCreate) v1.MobileDiscovery {
				d := mobileTestDiscovery(req)
				d.Capabilities = []v1.MobileProfile{}
				d.Displays = nil
				return d
			},
		},
		{
			name: "mismatched privilege tier",
			offer: func(req v1.MobileStrictCreate) v1.MobileDiscovery {
				d := mobileTestDiscovery(req)
				d.Capabilities[0].PrivilegeTier = v1.MobilePrivilegeAppSandbox
				return d
			},
		},
		{
			name: "missing action",
			offer: func(req v1.MobileStrictCreate) v1.MobileDiscovery {
				d := mobileTestDiscovery(req)
				d.Capabilities[0].Actions = []v1.MobileActionSpec{{Kind: "tap", CoordSpace: "frame"}}
				return d
			},
		},
		{
			name: "disallowed package",
			offer: func(req v1.MobileStrictCreate) v1.MobileDiscovery {
				d := mobileTestDiscovery(req)
				d.Capabilities[0].AllowedPackages = []string{"com.other.app"}
				return d
			},
		},
		{
			name: "missing display",
			offer: func(req v1.MobileStrictCreate) v1.MobileDiscovery {
				d := mobileTestDiscovery(req)
				d.Displays[0].ID = "1"
				return d
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := mobileTestRequest(false)
			var posts atomic.Int32
			payload := []byte(wireJSON(t, tc.offer(req)))
			c := newMobileTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					posts.Add(1)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				if r.Method+" "+r.RequestURI != mobileTestList {
					t.Errorf("unexpected request %s %s", r.Method, r.RequestURI)
				}
				writeDesktopResponse(t, w, http.StatusOK, payload)
			})

			if _, _, err := c.OpenStrictMobile(t.Context(), "m", req); !errors.Is(err, v1.ErrCapabilityUnavailable) {
				t.Fatalf("err = %v, want ErrCapabilityUnavailable", err)
			}
			if got := posts.Load(); got != 0 {
				t.Fatalf("sent %d POST requests, want 0", got)
			}
		})
	}
}

func TestStrictMobileLeakedTokenAndBadListingRejected(t *testing.T) {
	t.Parallel()
	req := mobileTestRequest(false)
	cases := []struct {
		name   string
		mutate func(*v1.MobileDiscovery)
	}{
		{
			name: "leaked control token",
			mutate: func(d *v1.MobileDiscovery) {
				leaked := mobileTestSession("ms-existing", req, true)
				leaked.Control.Token = "leaked-secret-token"
				d.Mobiles = []v1.MobileSession{leaked}
			},
		},
		{
			name: "wrong machine id",
			mutate: func(d *v1.MobileDiscovery) {
				other := mobileTestSession("ms-existing", req, true)
				other.MachineID = "other-machine"
				d.Mobiles = []v1.MobileSession{other}
			},
		},
		{
			name: "duplicate session id",
			mutate: func(d *v1.MobileDiscovery) {
				first := mobileTestSession("ms-dup", req, true)
				second := mobileTestSession("ms-dup", req, true)
				d.Mobiles = []v1.MobileSession{first, second}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := mobileTestDiscovery(req)
			tc.mutate(&d)
			payload := []byte(wireJSON(t, d))
			c := newScriptedMobileClient(t, mobileServerStep{
				route: mobileTestList,
				handle: func(w http.ResponseWriter, _ *http.Request) {
					writeDesktopResponse(t, w, http.StatusOK, payload)
				},
			})
			got, err := c.DiscoverMobiles(t.Context(), "m")
			if err == nil {
				t.Fatalf("expected error, got discovery %+v", got)
			}
			if len(got.Mobiles) != 0 {
				t.Fatalf("expected empty discovery on error, got %+v", got.Mobiles)
			}
		})
	}
}

func TestStrictMobileOutcomeUnknownAndConflictCodes(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	req := mobileTestRequest(false)
	portrait := mobileTestPNG(t, 360, 640)

	t.Run("action error without not_delivered returns ErrMobileOutcomeUnknown", func(t *testing.T) {
		t.Parallel()
		h, _ := openScriptedMobile(t, req,
			mobileServerStep{
				route: mobileTestShot,
				handle: func(w http.ResponseWriter, _ *http.Request) {
					writeMobileFrame(t, w, "obs-1", 360, 640, 0, portrait, nil)
				},
			},
			mobileServerStep{
				route: mobileTestAction,
				handle: func(w http.ResponseWriter, _ *http.Request) {
					writeDesktopResponse(t, w, http.StatusConflict, []byte(wireJSON(t, v1.Error{
						Code: "conflict", Message: "state changed",
					})))
				},
			},
			mobileServerStep{
				route: mobileTestClose,
				handle: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusNoContent)
				},
			},
		)
		if _, err := h.Screenshot(ctx, "mt1"); err != nil {
			t.Fatal(err)
		}
		_, err := h.Action(ctx, v1.MobileStrictAction{
			Kind: "tap", CoordSpace: "frame", X: new(10), Y: new(20),
			ControlToken: "mt1", ExpectedEpoch: 1, ObservationID: "obs-1",
		})
		if !errors.Is(err, ErrMobileOutcomeUnknown) {
			t.Fatalf("err = %v, want ErrMobileOutcomeUnknown", err)
		}
		if _, err := h.Screenshot(ctx, "mt1"); !errors.Is(err, ErrMobileOutcomeUnknown) {
			t.Fatalf("uncertain session screenshot err = %v, want ErrMobileOutcomeUnknown", err)
		}
		if err := h.Close(ctx); err != nil {
			t.Fatalf("expected Close to succeed after uncertain state, got %v", err)
		}
	})

	t.Run("secure_window_blocked and mobile_locked 409 preserved", func(t *testing.T) {
		t.Parallel()
		h, _ := openScriptedMobile(t, req,
			mobileServerStep{
				route: mobileTestShot,
				handle: func(w http.ResponseWriter, _ *http.Request) {
					writeDesktopResponse(t, w, http.StatusConflict, []byte(wireJSON(t, v1.Error{
						Code: v1.CodeSecureWindowBlocked, Message: "FLAG_SECURE active",
					})))
				},
			},
			mobileServerStep{
				route: mobileTestShot,
				handle: func(w http.ResponseWriter, _ *http.Request) {
					writeDesktopResponse(t, w, http.StatusConflict, []byte(wireJSON(t, v1.Error{
						Code: v1.CodeMobileLocked, Message: "device keyguard locked",
					})))
				},
			},
			mobileServerStep{
				route: mobileTestShot,
				handle: func(w http.ResponseWriter, _ *http.Request) {
					writeMobileFrame(t, w, "obs-1", 360, 640, 0, portrait, nil)
				},
			},
			mobileServerStep{
				route: mobileTestAction,
				handle: func(w http.ResponseWriter, _ *http.Request) {
					writeDesktopResponse(t, w, http.StatusConflict, []byte(wireJSON(t, v1.Error{
						Code: v1.CodeMobileLocked, Message: "locked before dispatch",
						Delivery: v1.DesktopDeliveryNotDelivered, Retry: new(false),
					})))
				},
			},
		)

		checkConflict := func(err error, wantCode string) {
			t.Helper()
			if errors.Is(err, ErrMobileOutcomeUnknown) {
				t.Fatalf("unexpected ErrMobileOutcomeUnknown for %s: %v", wantCode, err)
			}
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.Status != http.StatusConflict || apiErr.Detail.Code != wantCode {
				t.Fatalf("err = %v, want 409 %s", err, wantCode)
			}
		}

		_, err := h.Screenshot(ctx, "mt1")
		checkConflict(err, v1.CodeSecureWindowBlocked)

		_, err = h.Screenshot(ctx, "mt1")
		checkConflict(err, v1.CodeMobileLocked)

		if _, err := h.Screenshot(ctx, "mt1"); err != nil {
			t.Fatal(err)
		}
		_, err = h.Action(ctx, v1.MobileStrictAction{
			Kind: "tap", CoordSpace: "frame", X: new(10), Y: new(20),
			ControlToken: "mt1", ExpectedEpoch: 1, ObservationID: "obs-1",
		})
		checkConflict(err, v1.CodeMobileLocked)
	})

	t.Run("malformed action receipt returns ErrMobileOutcomeUnknown", func(t *testing.T) {
		t.Parallel()
		h, _ := openScriptedMobile(t, req,
			mobileServerStep{
				route: mobileTestShot,
				handle: func(w http.ResponseWriter, _ *http.Request) {
					writeMobileFrame(t, w, "obs-1", 360, 640, 0, portrait, nil)
				},
			},
			mobileServerStep{
				route: mobileTestAction,
				handle: func(w http.ResponseWriter, _ *http.Request) {
					writeDesktopResponse(t, w, http.StatusOK, []byte(wireJSON(t, mobileActionReceipt("input", "agent", 2, 360, 640, 0, ""))))
				},
			},
		)
		if _, err := h.Screenshot(ctx, "mt1"); err != nil {
			t.Fatal(err)
		}
		_, err := h.Action(ctx, v1.MobileStrictAction{
			Kind: "tap", CoordSpace: "frame", X: new(10), Y: new(20),
			ControlToken: "mt1", ExpectedEpoch: 1, ObservationID: "obs-1",
		})
		if !errors.Is(err, ErrMobileOutcomeUnknown) {
			t.Fatalf("err = %v, want ErrMobileOutcomeUnknown", err)
		}
	})
}

func TestStrictMobileRotationAndDuplicateObservation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	req := mobileTestRequest(false)
	portrait := mobileTestPNG(t, 360, 640)
	landscape := mobileTestPNG(t, 640, 360)

	landscapeTap := v1.MobileStrictAction{
		Kind: "tap", CoordSpace: "frame", X: new(500), Y: new(100),
		ControlToken: "mt1", ExpectedEpoch: 1, ObservationID: "obs-rot",
	}

	h, _ := openScriptedMobile(t, req,
		mobileServerStep{
			route: mobileTestShot,
			handle: func(w http.ResponseWriter, _ *http.Request) {
				writeMobileFrame(t, w, "obs-rot", 640, 360, 90, landscape, nil)
			},
		},
		mobileServerStep{
			route: mobileTestAction,
			handle: func(w http.ResponseWriter, r *http.Request) {
				if got := string(readBody(t, r)); got != wireJSON(t, landscapeTap) {
					t.Errorf("landscape tap body = %s, want %s", got, wireJSON(t, landscapeTap))
				}
				writeDesktopResponse(t, w, http.StatusOK, []byte(wireJSON(t, mobileActionReceipt("input", "agent", 1, 640, 360, 90, ""))))
			},
		},
		mobileServerStep{
			route: mobileTestShot,
			handle: func(w http.ResponseWriter, _ *http.Request) {
				// Reused observation ID must be rejected without reverting cached geometry.
				writeMobileFrame(t, w, "obs-rot", 360, 640, 0, portrait, nil)
			},
		},
		mobileServerStep{
			route: mobileTestShot,
			handle: func(w http.ResponseWriter, _ *http.Request) {
				// Duplicate single-value header must be rejected.
				writeMobileFrame(t, w, "obs-dup-hdr", 640, 360, 90, landscape, func(hdr http.Header) {
					hdr.Add(v1.MobileWidthHeader, "640")
				})
			},
		},
	)

	shot, err := h.Screenshot(ctx, "mt1")
	if err != nil || shot.Width != 640 || shot.Height != 360 || shot.Rotation != 90 {
		t.Fatalf("rotated screenshot = %+v, err = %v", shot, err)
	}
	if cur := h.Session(); cur.Width != 640 || cur.Height != 360 || cur.Rotation != 90 || cur.Displays[0].Rotation != 90 {
		t.Fatalf("expected rotated cached session, got %+v", cur)
	}

	// Coordinates valid only in portrait (360x640) must fail after rotating to landscape (640x360).
	if _, err := h.Action(ctx, v1.MobileStrictAction{
		Kind: "tap", CoordSpace: "frame", X: new(100), Y: new(500),
		ControlToken: "mt1", ExpectedEpoch: 1, ObservationID: "obs-rot",
	}); err == nil {
		t.Fatal("expected out-of-bounds portrait tap to be rejected after rotation")
	}

	if res, err := h.Action(ctx, landscapeTap); err != nil || res.Width != 640 || res.Height != 360 || res.Rotation != 90 {
		t.Fatalf("landscape tap = %+v, err = %v", res, err)
	}

	if _, err := h.Screenshot(ctx, "mt1"); err == nil {
		t.Fatal("expected duplicate observationId to be rejected")
	}
	if cur := h.Session(); cur.Width != 640 || cur.Height != 360 || cur.Rotation != 90 {
		t.Fatalf("duplicate observation mutated cached session: %+v", cur)
	}

	if _, err := h.Screenshot(ctx, "mt1"); err == nil {
		t.Fatal("expected duplicate X-Mobile-Width header to be rejected")
	}
}

func TestStrictMobileReadOnly(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	req := mobileTestRequest(true)
	portrait := mobileTestPNG(t, 360, 640)
	snap := newMobileTestSnapshot("", "", 0, 360, 640, 0, "", false)

	h, created := openScriptedMobile(t, req,
		mobileServerStep{
			route: mobileTestShot,
			handle: func(w http.ResponseWriter, r *http.Request) {
				assertMobileTokenHeader(t, r, "")
				writeMobileFrame(t, w, "", 360, 640, 0, portrait, nil)
			},
		},
		mobileServerStep{
			route: mobileTestSnapshot,
			handle: func(w http.ResponseWriter, r *http.Request) {
				assertMobileTokenHeader(t, r, "")
				writeDesktopResponse(t, w, http.StatusOK, []byte(wireJSON(t, snap)))
			},
		},
		mobileServerStep{
			route: mobileTestClose,
			handle: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			},
		},
	)
	if created.Control.Mode != v1.MobilePolicyReadOnly || created.Control.Token != "" {
		t.Fatalf("unexpected read_only session: %+v", created)
	}

	if _, err := h.Screenshot(ctx, "unexpected-token"); err == nil {
		t.Fatal("expected non-empty token on read_only screenshot to be rejected")
	}
	if _, err := h.Screenshot(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Snapshot(ctx, "", v1.DesktopElementQuery{}); err != nil {
		t.Fatal(err)
	}

	_, err := h.Action(ctx, v1.MobileStrictAction{
		Kind: "tap", CoordSpace: "frame", X: new(1), Y: new(1),
		ControlToken: "mt1", ExpectedEpoch: 1, ObservationID: "obs-1",
	})
	if !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Fatalf("read_only Action err = %v, want ErrCapabilityUnavailable", err)
	}

	_, key := desktopOperator(t)
	sig, err := mobileauth.SignControl(key, "m", "ms1", "manual", 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.Control(ctx, v1.DesktopStrictControl{Owner: "manual", ExpectedEpoch: 1}, sig); !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Fatalf("read_only Control err = %v, want ErrCapabilityUnavailable", err)
	}

	if err := h.Close(ctx); err != nil {
		t.Fatal(err)
	}
}
