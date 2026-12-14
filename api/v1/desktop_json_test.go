package v1_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// Exact bytes of the two POST bodies in DESKTOP_ISOLATION.md, without a final LF.
const (
	managedJSON = `{"width":800,"height":600,"require":{"target":"managed","inputPolicy":"isolated",
 "appId":"gam.fixture.editor","observations":["screenshot"],
 "actions":[{"kind":"click","coordSpace":"frame","button":"left"},{"kind":"type"}]}}`
	unavailableJSON = `{"displayId":"d1","require":{"target":"interactive","inputPolicy":"isolated",
 "observations":["screenshot"],"actions":[{"kind":"type"}]}}`
	readOnlyJSON = `{"displayId":"d1","require":{"target":"interactive","inputPolicy":"read_only","observations":["windows","tree"],"actions":[]}}`
	fenceJSON    = `"control_token":"t1","expectedEpoch":1,"observationId":"o1"`
	clickJSON    = `{"kind":"click","coordSpace":"frame","button":"left","x":0,"y":0,` + fenceJSON + `}`
	typeJSON     = `{"kind":"type","text":"",` + fenceJSON + `}`
	setValueJSON = `{"kind":"set_value","mode":"accessibility","windowId":"w1","ref":"e1","text":"",` + fenceJSON + `}`
)

func TestDesktopContentDigestChecksTransmittedBytes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ body, digest string }{
		{managedJSON, "sha-256=:knPG+k6wLFPUfFmYQrdLy7yGcphdJnMWj9eAScbhSL8=:"},
		{unavailableJSON, "sha-256=:hzAJt18hyT7NzYGSAzRfYl8xnigWriRhVqYGp4Nq4Ws=:"},
	} {
		data := []byte(tc.body)
		if got := v1.DesktopContentDigest(data); got != tc.digest {
			t.Fatalf("Content-Digest = %q, want %q", got, tc.digest)
		}
		if err := v1.VerifyDesktopContentDigest(data, []string{tc.digest}); err != nil {
			t.Fatal(err)
		}
		for _, values := range [][]string{nil, {""}, {tc.digest, tc.digest}, {tc.digest + ", " + tc.digest}, {" " + tc.digest}, {strings.ToUpper(tc.digest)}} {
			if err := v1.VerifyDesktopContentDigest(data, values); err == nil {
				t.Errorf("accepted digest %q", values)
			}
		}
	}
	shorter := strings.Replace(managedJSON, `,{"kind":"type"}`, "", 1)
	for _, changed := range []string{shorter, managedJSON + "\n"} {
		if err := json.Unmarshal([]byte(changed), &v1.DesktopStrictCreate{}); err != nil {
			t.Fatalf("altered request should still be structurally valid: %v", err)
		}
		if err := v1.VerifyDesktopContentDigest([]byte(changed), []string{v1.DesktopContentDigest([]byte(managedJSON))}); err == nil {
			t.Fatal("digest did not detect altered request")
		}
	}
	if err := v1.VerifyDesktopContentDigest(nil, []string{v1.DesktopContentDigest(nil)}); err == nil {
		t.Fatal("accepted empty body with matching digest")
	}
}

func TestDesktopLegacyCreateRejectsNegotiation(t *testing.T) {
	t.Parallel()
	for _, body := range []string{managedJSON, `{"require":null}`, `{"Require":{}}`, `{"\u0072equire":{}}`} {
		// Same decoder and old request type used by POST desktops.
		dec := json.NewDecoder(strings.NewReader(body))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&v1.DesktopCreate{}); err == nil {
			t.Errorf("legacy request accepted %s", body)
		}
	}
}

func TestDesktopStrictCreateRejectsAmbiguousWire(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		"", " ", "null", "[]", "{}", managedJSON + "{}", `{"require":null}`, `{"require":{}}`, `{"width":800,"height":600}`,
		`{"require":{},"require":` + strings.SplitN(managedJSON, `"require":`, 2)[1],
		strings.Replace(managedJSON, `"width"`, `"width":800,"\u0077idth"`, 1),
		strings.Replace(managedJSON, `"width"`, `"Width"`, 1),
		strings.Replace(managedJSON, `"width"`, `"displayId":"","width"`, 1),
		strings.Replace(managedJSON, `"width"`, `"extra":0,"width"`, 1),
		strings.Replace(managedJSON, `"appId"`, `"AppId"`, 1),
		strings.Replace(managedJSON, `"appId"`, `"appId":"other","appId"`, 1),
		strings.Replace(managedJSON, `"appId"`, `"extra":false,"appId"`, 1),
		strings.Replace(managedJSON, `"appId":"gam.fixture.editor",`, "", 1),
		strings.Replace(managedJSON, `"observations"`, `"Observations"`, 1),
		strings.Replace(managedJSON, `["screenshot"]`, `[]`, 1),
		strings.Replace(managedJSON, `["screenshot"]`, `null`, 1),
		strings.Replace(managedJSON, `["screenshot"]`, `[null]`, 1),
		strings.Replace(managedJSON, `["screenshot"]`, `["screenshot","screenshot"]`, 1),
		strings.Replace(managedJSON, `"button"`, `"Button"`, 1),
		strings.Replace(managedJSON, `"button"`, `"button":"left","button"`, 1),
		strings.Replace(managedJSON, `"button"`, `"mode":"","button"`, 1),
		strings.Replace(managedJSON, `"button"`, `"extra":1,"button"`, 1),
		strings.Replace(managedJSON, `{"kind":"type"}`, `null`, 1),
		strings.Replace(managedJSON, `{"kind":"type"}`, `{"kind":"type","key":null}`, 1),
		strings.Replace(managedJSON, `{"kind":"type"}`, `{"kind":"type"},{"kind":"type"}`, 1),
		strings.Replace(readOnlyJSON, `,"actions":[]`, "", 1),
		strings.Replace(readOnlyJSON, `"actions":[]`, `"actions":null`, 1),
		strings.Replace(readOnlyJSON, `"actions":[]`, `"actions":[{"kind":"type"}]`, 1),
		strings.Replace(readOnlyJSON, `"displayId"`, `"width":0,"displayId"`, 1),
		strings.Replace(readOnlyJSON, `"target"`, `"appId":"","target"`, 1),
		strings.Replace(readOnlyJSON, "read_only", "shared", 1),
		strings.Replace(readOnlyJSON, "read_only", "targeted", 1),
	} {
		got := v1.DesktopStrictCreate{DisplayID: "saved"}
		if err := v1.DecodeDesktopJSON([]byte(body), &got); err == nil || errors.Is(err, v1.ErrCapabilityUnavailable) {
			t.Errorf("expected malformed request for %s, got %v", body, err)
		}
		if got.DisplayID != "saved" || got.Width != 0 || got.Require.Actions != nil {
			t.Errorf("invalid request mutated destination: %+v", got)
		}
	}
}

func TestDesktopStrictActionPresenceAndText(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		clickJSON, typeJSON, setValueJSON,
		`{"kind":"key","key":"enter",` + fenceJSON + `}`,
		`{"kind":"invoke","mode":"accessibility","windowId":"w1","ref":"e1",` + fenceJSON + `}`,
		`{"kind":"type","text":"中文\ud83d\ude00\\ud800",` + fenceJSON + `}`,
	} {
		var got, roundTrip v1.DesktopStrictAction
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		data, err := v1.EncodeDesktopJSON(got)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &roundTrip); err != nil || !reflect.DeepEqual(got, roundTrip) {
			t.Fatalf("round trip %s -> %s: %v", body, data, err)
		}
		if body == clickJSON && (got.X == nil || *got.X != 0 || got.Y == nil || *got.Y != 0) {
			t.Fatal("lost zero coordinates")
		}
		if (body == typeJSON || body == setValueJSON) && (got.Text == nil || *got.Text != "") {
			t.Fatal("lost empty text")
		}
	}
	for _, body := range []string{
		strings.Replace(clickJSON, `"x":0,`, "", 1), strings.Replace(clickJSON, `"y":0,`, "", 1),
		strings.Replace(clickJSON, `"x":0`, `"x":null`, 1), strings.Replace(clickJSON, `"x":0`, `"x":0.1`, 1),
		strings.Replace(clickJSON, `"x":0`, `"x":-1`, 1), strings.Replace(clickJSON, `"x":0`, `"x":1,"x":0`, 1),
		strings.Replace(clickJSON, "frame", "screen", 1), strings.Replace(clickJSON, "left", "right", 1),
		strings.Replace(clickJSON, `"kind"`, `"windowId":"w","kind"`, 1),
		strings.Replace(clickJSON, `"kind"`, `"displayId":"d2","kind"`, 1),
		strings.Replace(typeJSON, `"text":"",`, "", 1), strings.Replace(typeJSON, `"text":""`, `"text":null`, 1),
		strings.Replace(typeJSON, `"text"`, `"Text"`, 1), strings.Replace(typeJSON, `"text"`, `"x":0,"text"`, 1),
		strings.Replace(typeJSON, `"text"`, `"key":"","text"`, 1), strings.Replace(typeJSON, `"text"`, `"mode":"auto","text"`, 1),
		strings.Replace(typeJSON, `""`, `"\ud800"`, 1), strings.Replace(typeJSON, `""`, `"\udfff\udfff"`, 1),
		strings.Replace(typeJSON, `""`, `"\u0000"`, 1), strings.Replace(typeJSON, `""`, "\"\xff\"", 1),
		strings.Replace(typeJSON, `""`, `"`+strings.Repeat("界", 1366)+`"`, 1),
		strings.Replace(typeJSON, `"expectedEpoch":1`, `"expectedEpoch":0`, 1),
		strings.Replace(typeJSON, `"expectedEpoch":1`, `"expectedEpoch":18446744073709551616`, 1),
		strings.Replace(typeJSON, `"control_token":"t1",`, "", 1), strings.Replace(typeJSON, `"observationId"`, `"ObservationID"`, 1),
		strings.Replace(typeJSON, `"observationId":"o1"`, `"observationId":""`, 1),
		strings.Replace(setValueJSON, `"windowId":"w1",`, "", 1), strings.Replace(setValueJSON, `"ref":"e1",`, "", 1),
		strings.Replace(setValueJSON, `"text":"",`, "", 1), strings.Replace(setValueJSON, "accessibility", "auto", 1),
		strings.Replace(setValueJSON, "accessibility", "input", 1), strings.Replace(setValueJSON, "accessibility", "background", 1),
		strings.Replace(setValueJSON, "set_value", "invoke", 1),
		`{"kind":"key","key":"ctrl+c",` + fenceJSON + `}`,
		`{"kind":"key","key":"c","modifiers":[],` + fenceJSON + `}`,
		`{"kind":"click","control_token":"legacy"}`,
	} {
		if err := json.Unmarshal([]byte(body), &v1.DesktopStrictAction{}); err == nil {
			t.Errorf("accepted invalid action %.200s", body)
		}
	}
}

func TestDesktopDiscoveryDoesNotAcceptPartialOrLegacyOffers(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		`{"desktops":[]}`, `{"desktops":[],"capabilities":null}`, `{"capabilities":[]}`,
		`{"desktops":[],"capabilities":[null]}`, `{"desktops":[],"capabilities":[{}]}`,
		`{"desktops":[],"capabilities":[],"Capabilities":[]}`,
		`{"desktops":[],"capabilities":[],"capabilities":[]}`,
		`{"desktops":[{}],"capabilities":[]}`,
		`{"desktops":[],"capabilities":[{"target":"interactive","inputPolicy":"read_only","observations":["windows"],"actions":[]}]}`,
	} {
		if err := json.Unmarshal([]byte(body), &v1.DesktopDiscovery{}); err == nil {
			t.Errorf("accepted incomplete discovery %s", body)
		}
	}
	var d v1.DesktopDiscovery
	if err := json.Unmarshal([]byte(`{"desktops":[],"capabilities":[]}`), &d); err != nil {
		t.Fatal(err)
	}
	if err := d.Match(managedRequest()); !errors.Is(err, v1.ErrCapabilityUnavailable) {
		t.Errorf("empty discovery matched: %v", err)
	}
}
