package v1_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func TestDesktopObservationScope(t *testing.T) {
	t.Parallel()
	ro := interactiveRequest("read_only").Require
	list := v1.DesktopElementQuery{}
	tree := v1.DesktopElementQuery{IncludeTree: true, WindowID: "w1"}
	if err := ro.ValidateSnapshot(list); err != nil {
		t.Fatal(err)
	}
	if err := ro.ValidateSnapshot(tree); err != nil {
		t.Fatal(err)
	}
	for _, q := range []v1.DesktopElementQuery{
		{IncludeTree: true},
		{WindowID: "w1"},
		{WindowTitle: "active"},
		{Name: "Save"},
		{IncludeTree: true, WindowID: "w1", WindowTitle: "other"},
		{IncludeTree: true, WindowID: "w1", MaxDepth: 13},
	} {
		if err := ro.ValidateSnapshot(q); err == nil {
			t.Errorf("accepted implicit or invalid target %+v", q)
		}
	}
	ro.Observations = []string{"windows"}
	if err := ro.ValidateSnapshot(tree); !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Errorf("read unbound tree: %v", err)
	}
	if err := ro.ValidateScreenshot(v1.DesktopScreenshotOptions{}, "d1"); !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Errorf("unbound screenshot fallback: %v", err)
	}
	frame := managedRequest().Require
	if err := frame.ValidateSnapshot(list); !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Errorf("listed unbound windows: %v", err)
	}
	if err := frame.ValidateScreenshot(v1.DesktopScreenshotOptions{DisplayID: "d1"}, "d1"); err != nil {
		t.Fatal(err)
	}
	for _, o := range []v1.DesktopScreenshotOptions{{DisplayID: "d2"}, {MaxHeight: 600}, {MaxWidth: 800}, {Region: &v1.DesktopRect{Width: 1000, Height: 1000}}} {
		if err := frame.ValidateScreenshot(o, "d1"); err == nil {
			t.Errorf("accepted other display, crop or scale %+v", o)
		}
	}
}

func TestDesktopObservationsRequireMatchingMetadata(t *testing.T) {
	t.Parallel()
	s := initialSession(managedRequest().Require)
	s.Displays = []v1.DesktopDisplay{{ID: "d1", Width: 800, Height: 600, ScaleFactor: 1}}
	frame := v1.DesktopScreenshotResult{PNG: []byte("fixture"), Width: 800, Height: 600, DisplayID: "d1", ObservationID: "o1"}
	if err := frame.ValidateFor(s); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*v1.DesktopScreenshotResult){
		func(r *v1.DesktopScreenshotResult) { r.ObservationID = "" },
		func(r *v1.DesktopScreenshotResult) { r.ObservationID = "o1,o2" },
		func(r *v1.DesktopScreenshotResult) { r.DisplayID = "d2" },
		func(r *v1.DesktopScreenshotResult) { r.Width-- },
		func(r *v1.DesktopScreenshotResult) { r.DisplayWidth = 1600 },
		func(r *v1.DesktopScreenshotResult) { r.ScaleFactor = 2 },
		func(r *v1.DesktopScreenshotResult) { r.Region = &v1.DesktopRect{} },
		func(r *v1.DesktopScreenshotResult) { r.PNG = nil },
	} {
		bad := frame
		mutate(&bad)
		if bad.ValidateFor(s) == nil {
			t.Errorf("accepted invalid screenshot metadata %+v", bad)
		}
	}
	s = initialSession(interactiveRequest("targeted").Require)
	if err := frame.ValidateFor(s); !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Errorf("received unbound screenshot: %v", err)
	}
	q := v1.DesktopElementQuery{IncludeTree: true, WindowID: "w1"}
	snap := v1.DesktopSnapshot{
		DisplayID: "d1", Width: 800, Height: 600, ControlOwner: "agent", ControlEpoch: 1, ObservationID: "o2",
		Windows: []v1.DesktopWindow{{ID: "w1"}}, Displays: []v1.DesktopDisplay{}, ElementsWindowID: "w1",
		Elements: []v1.DesktopUIElement{{WindowID: "w1", Ref: "e1"}},
	}
	if err := snap.ValidateFor(s, q); err != nil {
		t.Fatal(err)
	}
	if err := snap.ValidateFor(s, v1.DesktopElementQuery{}); !errors.Is(err, v1.ErrElementStale) {
		t.Errorf("unexpected tree during list: %v", err)
	}
	for _, mutate := range []func(*v1.DesktopSnapshot){
		func(r *v1.DesktopSnapshot) { r.ElementsWindowID = "w2" },
		func(r *v1.DesktopSnapshot) { r.Displays = []v1.DesktopDisplay{{ID: "d2", Width: 800, Height: 600}} },
		func(r *v1.DesktopSnapshot) { r.Elements = []v1.DesktopUIElement{{WindowID: "w2", Ref: "e1"}} },
		func(r *v1.DesktopSnapshot) { r.Elements = append(r.Elements, r.Elements[0]) },
		func(r *v1.DesktopSnapshot) { r.ControlEpoch++ },
		func(r *v1.DesktopSnapshot) { r.ObservationNeeded = true },
		func(r *v1.DesktopSnapshot) { r.DesktopLocked = true },
	} {
		bad := snap
		mutate(&bad)
		if bad.ValidateFor(s, q) == nil {
			t.Errorf("accepted invalid snapshot %+v", bad)
		}
	}
	snap.Windows = nil
	if _, err := v1.EncodeDesktopJSON(snap); err == nil {
		t.Fatal("encoded required windows list as null")
	}
}

func TestDesktopActionsCheckBoundAndElement(t *testing.T) {
	t.Parallel()
	click := v1.DesktopStrictAction{Kind: "click", CoordSpace: "frame", Button: "left", X: new(799), Y: new(599), ControlToken: "t1", ExpectedEpoch: 1, ObservationID: "o1"}
	managed := managedRequest().Require
	if err := click.ValidateFor(managed, 800, 600); err != nil {
		t.Fatal(err)
	}
	if click.ValidateFor(managed, 799, 600) == nil || click.ValidateFor(managed, 800, 599) == nil {
		t.Fatal("out-of-frame click accepted")
	}
	for _, policy := range []string{"read_only", "targeted", "shared"} {
		if err := click.ValidateFor(interactiveRequest(policy).Require, 800, 600); !errors.Is(err, v1.ErrCapabilityUnavailable) {
			t.Errorf("unbound click against %s: %v", policy, err)
		}
	}
	key := v1.DesktopStrictAction{Kind: "key", Key: "enter", ControlToken: "t1", ExpectedEpoch: 1, ObservationID: "o1"}
	shared := interactiveRequest("shared").Require
	if err := key.ValidateFor(shared, 800, 600); err != nil {
		t.Fatal(err)
	}
	key.Key = "return"
	if err := key.ValidateFor(shared, 800, 600); !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Errorf("single-key alias bypassed exact allowlist: %v", err)
	}
	var set v1.DesktopStrictAction
	if err := json.Unmarshal([]byte(setValueJSON), &set); err != nil {
		t.Fatal(err)
	}
	if err := set.ValidateFor(interactiveRequest("targeted").Require, 800, 600); err != nil {
		t.Fatal(err)
	}
	element := v1.DesktopUIElement{WindowID: "w1", Ref: "e1", Enabled: true, Actions: []string{"set_value"}}
	if err := set.ValidateElement(element); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*v1.DesktopUIElement){
		func(e *v1.DesktopUIElement) { e.WindowID = "w2" },
		func(e *v1.DesktopUIElement) { e.Ref = "e2" },
	} {
		other := element
		mutate(&other)
		if err := set.ValidateElement(other); !errors.Is(err, v1.ErrElementStale) {
			t.Errorf("stale target error = %v", err)
		}
	}
	for _, mutate := range []func(*v1.DesktopUIElement){
		func(e *v1.DesktopUIElement) { e.Enabled = false },
		func(e *v1.DesktopUIElement) { e.ReadOnly = true },
		func(e *v1.DesktopUIElement) { e.Actions = []string{"invoke"} },
	} {
		other := element
		mutate(&other)
		if err := set.ValidateElement(other); !errors.Is(err, v1.ErrCapabilityUnavailable) {
			t.Errorf("unsupported element error = %v", err)
		}
	}
}

func TestDesktopControlChecksCredentialsAndRotation(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		`{"mode":"manual"}`, `{"owner":"manual"}`, `{"owner":"manual","expectedEpoch":0}`,
		`{"owner":"agent","expectedEpoch":2}`, `{"owner":"agent","expectedEpoch":2,"control_token":null}`,
		`{"owner":"manual","expectedEpoch":1,"control_token":""}`, `{"owner":"manual","expectedEpoch":1,"mode":"manual"}`,
		`{"owner":"manual","expectedEpoch":1,"expectedEpoch":2}`, `{"owner":"manual","ExpectedEpoch":1}`,
	} {
		if err := json.Unmarshal([]byte(body), &v1.DesktopStrictControl{}); err == nil {
			t.Errorf("accepted invalid transfer %s", body)
		}
	}
	for _, request := range []v1.DesktopStrictControl{{Owner: "manual", ExpectedEpoch: 1}, {Owner: "agent", ExpectedEpoch: 2, ControlToken: "old"}} {
		if err := request.ValidateFor(managedRequest().Require); err != nil {
			t.Fatal(err)
		}
		if err := request.ValidateFor(interactiveRequest("read_only").Require); !errors.Is(err, v1.ErrCapabilityUnavailable) {
			t.Error("read_only allowed control")
		}
		response := v1.DesktopControlResult{ID: "s", Mode: request.Owner, Token: "new", ControlOwner: request.Owner, ControlEpoch: request.ExpectedEpoch + 1, ObservationNeeded: true}
		if err := request.ValidateResult(response, "s", "old"); err != nil {
			t.Fatal(err)
		}
		for _, mutate := range []func(*v1.DesktopControlResult){
			func(r *v1.DesktopControlResult) { r.Token = "old" },
			func(r *v1.DesktopControlResult) { r.Token = "" },
			func(r *v1.DesktopControlResult) { r.ID = "other" },
			func(r *v1.DesktopControlResult) { r.ControlOwner = "" },
			func(r *v1.DesktopControlResult) { r.Mode = "" },
			func(r *v1.DesktopControlResult) { r.ControlEpoch-- },
			func(r *v1.DesktopControlResult) { r.ControlEpoch++ },
			func(r *v1.DesktopControlResult) { r.ObservationNeeded = false },
		} {
			bad := response
			mutate(&bad)
			if err := request.ValidateResult(bad, "s", "old"); err == nil {
				t.Errorf("accepted invalid transfer receipt %+v", bad)
			}
		}
	}
}

const receiptJSON = `{"ok":true,"method":"input","delivery":"unverified","retry":false,"controlOwner":"agent","controlEpoch":1,"observationNeeded":true,"displayId":"d1","width":800,"height":600}`

func TestDesktopStrictDeliveryRequiresCompleteSuccess(t *testing.T) {
	t.Parallel()
	var action v1.DesktopStrictAction
	if err := json.Unmarshal([]byte(clickJSON), &action); err != nil {
		t.Fatal(err)
	}
	s := initialSession(managedRequest().Require)
	for _, delivery := range []string{"verified", "unverified"} {
		var result v1.DesktopActionResult
		body := strings.Replace(receiptJSON, "unverified", delivery, 1)
		if err := v1.DecodeDesktopJSON([]byte(body), &result); err != nil {
			t.Fatal(err)
		}
		if err := action.ValidateResult(result, s); err != nil {
			t.Fatal(err)
		}
		data, err := v1.EncodeDesktopJSON(result)
		if err != nil || !strings.Contains(string(data), `"retry":false`) {
			t.Errorf("explicit retry:false lost: %s, %v", data, err)
		}
	}
	for _, body := range []string{
		"", "null", `{}`, `{"ok":true}`, strings.TrimSuffix(receiptJSON, "}"),
		strings.Replace(receiptJSON, `,"retry":false`, "", 1), strings.Replace(receiptJSON, `false`, `null`, 1),
		strings.Replace(receiptJSON, `false`, `true`, 1), strings.Replace(receiptJSON, `"retry"`, `"Retry"`, 1),
		strings.Replace(receiptJSON, `"retry"`, `"retry":true,"retry"`, 1),
		strings.Replace(receiptJSON, `"delivery":"unverified",`, "", 1), strings.Replace(receiptJSON, "unverified", "not_delivered", 1),
		strings.Replace(receiptJSON, `"observationNeeded":true`, `"observationNeeded":false`, 1),
		strings.Replace(receiptJSON, `"controlEpoch":1`, `"controlEpoch":2`, 1),
		strings.Replace(receiptJSON, `"agent"`, `"manual"`, 1), strings.Replace(receiptJSON, "input", "accessibility", 1),
		strings.Replace(receiptJSON, "d1", "d2", 1), strings.Replace(receiptJSON, "800", "799", 1),
	} {
		var result v1.DesktopActionResult
		if err := v1.DecodeDesktopJSON([]byte(body), &result); err == nil && action.ValidateResult(result, s) == nil {
			t.Errorf("accepted unreliable success %s", body)
		}
	}
}

func TestDesktopErrorNeverAuthorizesRetry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		body  string
		valid bool
	}{
		{`{"code":"capability_unavailable","message":"no candidate"}`, true},
		{`{"code":"element_stale","message":"stale","delivery":"not_delivered","retry":false}`, true},
		{`{"code":"outcome_unknown","message":"timeout","retry":false}`, true},
		{`{"code":"outcome_unknown","message":"timeout"}`, false},
		{`{"code":"outcome_unknown","message":"timeout","retry":true}`, false},
		{`{"code":"outcome_unknown","message":"timeout","delivery":"not_delivered","retry":false}`, false},
		{`{"code":"element_stale","message":"stale","delivery":"not_delivered"}`, false},
		{`{"code":"element_stale","message":"stale","delivery":"verified","retry":false}`, false},
	} {
		var reply v1.Error
		if err := v1.DecodeDesktopJSON([]byte(tc.body), &reply); (err == nil) != tc.valid {
			t.Errorf("%s: %v", tc.body, err)
		}
	}
}
