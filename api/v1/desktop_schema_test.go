package v1_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func desktopSchemaCheck(t *testing.T) func(any, string, bool) {
	t.Helper()
	var doc schemaDoc
	if err := json.Unmarshal(v1.SchemaJSON(), &doc); err != nil {
		t.Fatal(err)
	}
	return func(dst any, body string, valid bool) {
		t.Helper()
		name := reflect.TypeOf(dst).Elem().Name()
		switch dst.(type) {
		case *v1.DesktopSession, *v1.DesktopActionResult, *v1.DesktopControlResult, *v1.Error:
			name = "DesktopStrict" + strings.TrimPrefix(name, "Desktop")
		}
		var raw any
		if err := json.Unmarshal([]byte(body), &raw); err != nil {
			t.Fatal(err)
		}
		wireErr := v1.DecodeDesktopJSON([]byte(body), dst)
		rule, ok := doc.Defs[name]
		if !ok {
			t.Fatalf("missing $defs.%s", name)
		}
		schemaErr := validateExtensionSchema(doc, rule, raw)
		if (wireErr == nil) != valid || (schemaErr == nil) != valid {
			t.Errorf("%s %s: want valid=%v, protocol error=%v, schema error=%v", name, body, valid, wireErr, schemaErr)
		}
	}
}

func TestNegotiatedDesktopWireMatchesSchema(t *testing.T) {
	t.Parallel()
	check := desktopSchemaCheck(t)
	for _, body := range []string{managedJSON, unavailableJSON, readOnlyJSON} {
		check(&v1.DesktopStrictCreate{}, body, true)
	}
	check(&v1.DesktopCreate{}, managedJSON, false)
	for _, body := range []string{
		`{}`, `{"require":null}`, `{"require":{}}`, strings.Replace(managedJSON, `"width":800,`, "", 1),
		strings.Replace(managedJSON, "800", "1921", 1), strings.Replace(managedJSON, `"target"`, `"Target"`, 1),
		strings.Replace(managedJSON, `"appId":"gam.fixture.editor",`, "", 1),
		strings.Replace(managedJSON, `"appId"`, `"extra":0,"appId"`, 1),
		strings.Replace(managedJSON, `"button":"left"`, `"button":"left","key":"a"`, 1),
		strings.Replace(managedJSON, `"frame"`, `"screen"`, 1), strings.Replace(managedJSON, `"kind":"type"`, `"kind":"key"`, 1),
		strings.Replace(managedJSON, `"kind":"type"`, `"kind":"click","coordSpace":"frame","button":"left"`, 1),
		strings.Replace(readOnlyJSON, `,"actions":[]`, "", 1), strings.Replace(readOnlyJSON, `"actions":[]`, `"actions":null`, 1),
		strings.Replace(readOnlyJSON, `"actions":[]`, `"actions":[{"kind":"type"}]`, 1), strings.Replace(readOnlyJSON, "read_only", "shared", 1),
		strings.Replace(readOnlyJSON, `"windows",`, "", 1), strings.Replace(readOnlyJSON, `"windows",`, `"windows","windows",`, 1),
		strings.Replace(readOnlyJSON, `"displayId":"d1",`, "", 1), strings.Replace(readOnlyJSON, `"target"`, `"appId":"app","target"`, 1),
	} {
		check(&v1.DesktopStrictCreate{}, body, false)
	}
	for _, body := range []string{clickJSON, typeJSON, setValueJSON, `{"kind":"key","key":"enter",` + fenceJSON + `}`} {
		check(&v1.DesktopStrictAction{}, body, true)
	}
	for _, body := range []string{
		strings.Replace(clickJSON, `"x":0,`, "", 1), strings.Replace(clickJSON, `"x":0`, `"x":null`, 1),
		strings.Replace(clickJSON, "left", "right", 1), strings.Replace(clickJSON, `"kind"`, `"mode":"accessibility","kind"`, 1),
		strings.Replace(typeJSON, `"text":"",`, "", 1), strings.Replace(typeJSON, `"text":""`, `"text":null`, 1),
		strings.Replace(typeJSON, `"expectedEpoch":1`, `"expectedEpoch":0`, 1), strings.Replace(typeJSON, `"observationId"`, `"ObservationID"`, 1),
		strings.Replace(setValueJSON, `"windowId":"w1",`, "", 1), strings.Replace(setValueJSON, "accessibility", "background", 1),
		`{"kind":"key","key":"ctrl+x",` + fenceJSON + `}`,
	} {
		check(&v1.DesktopStrictAction{}, body, false)
	}
	check(&v1.DesktopStrictControl{}, `{"owner":"manual","expectedEpoch":1}`, true)
	check(&v1.DesktopStrictControl{}, `{"owner":"agent","expectedEpoch":2,"control_token":"t2"}`, true)
	check(&v1.DesktopStrictControl{}, `{"owner":"agent","expectedEpoch":2}`, false)
	check(&v1.DesktopStrictControl{}, `{"mode":"manual","expectedEpoch":1}`, false)
	check(&v1.DesktopControlResult{}, `{"id":"s","mode":"manual","token":"t2","controlOwner":"manual","controlEpoch":2,"observationNeeded":true}`, true)
	check(&v1.DesktopControlResult{}, `{"id":"s","mode":"manual","token":"t2","controlOwner":"agent","controlEpoch":2,"observationNeeded":true}`, false)
	check(&v1.DesktopControlResult{}, `{"mode":"manual","token":"t2"}`, false)
	check(&v1.DesktopActionResult{}, receiptJSON, true)
	check(&v1.DesktopActionResult{}, strings.Replace(receiptJSON, `"delivery":"unverified","retry":false,`, "", 1), false)
	check(&v1.DesktopActionResult{}, strings.Replace(receiptJSON, "false", "true", 1), false)
	check(&v1.DesktopActionResult{}, strings.Replace(receiptJSON, `"retry":false,`, "", 1), false)
	check(&v1.DesktopActionResult{}, strings.Replace(receiptJSON, "unverified", "not_delivered", 1), false)
	check(&v1.Error{}, `{"code":"outcome_unknown","message":"timeout","retry":false}`, true)
	check(&v1.Error{}, `{"code":"outcome_unknown","message":"timeout"}`, false)
	check(&v1.Error{}, `{"code":"outcome_unknown","message":"timeout","delivery":"not_delivered","retry":false}`, false)
	check(&v1.DesktopDiscovery{}, `{"desktops":[]}`, false)
	check(&v1.DesktopDiscovery{}, `{"desktops":[],"capabilities":[]}`, true)
	for _, req := range []v1.DesktopStrictCreate{managedRequest(), interactiveRequest("read_only"), interactiveRequest("targeted"), interactiveRequest("shared")} {
		s := initialSession(req.Require)
		data, err := v1.EncodeDesktopJSON(s)
		if err != nil {
			t.Fatal(err)
		}
		check(&v1.DesktopSession{}, string(data), true)
		if s.Control.Token != "" {
			check(&v1.DesktopSession{}, strings.Replace(string(data), `"token":"t1"`, `"token":""`, 1), false)
			check(&v1.DesktopSession{}, strings.Replace(string(data), `"observationNeeded":true,`, "", 1), false)
		}
		s.Control.Token = ""
		d := offer(req.Require)
		d.Desktops = []v1.DesktopSession{s}
		data, err = v1.EncodeDesktopJSON(d)
		if err != nil {
			t.Fatal(err)
		}
		check(&v1.DesktopDiscovery{}, string(data), true)
		check(&v1.DesktopDiscovery{}, strings.Replace(string(data), `"token":""`, `"token":"leak"`, 1), false)
	}
}

func TestDesktopNegotiatedSessionSchema(t *testing.T) {
	t.Parallel()
	check := desktopSchemaCheck(t)
	checkValue := func(dst, value any, valid bool) {
		t.Helper()
		data, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		check(dst, string(data), valid)
	}
	profile := interactiveRequest("shared").Require
	d := offer(profile)
	checkListing := func(s v1.DesktopSession, valid bool) {
		t.Helper()
		s.Control.Token = ""
		d.Desktops = []v1.DesktopSession{s}
		checkValue(&v1.DesktopDiscovery{}, d, valid)
	}
	for _, mutate := range []func(*v1.DesktopSession){
		func(s *v1.DesktopSession) { s.ID = "" },
		func(s *v1.DesktopSession) { s.ID = "../s" },
		func(s *v1.DesktopSession) { s.MachineID = "" },
		func(s *v1.DesktopSession) { s.Control.Mode = "manual" },
		func(s *v1.DesktopSession) { s.ControlOwner = "manual" },
		func(s *v1.DesktopSession) { s.Displays[0].DPI = -1 },
		func(s *v1.DesktopSession) { s.Displays[0].ScaleFactor = -1 },
		func(s *v1.DesktopSession) { s.Displays = append(s.Displays, s.Displays[0]) },
		func(s *v1.DesktopSession) { s.ExpiresAt = "2099-12-14T12:00:00+24:00" },
		func(s *v1.DesktopSession) { s.ExpiresAt = "2099-12-14T12:00:00-01:60" },
		func(s *v1.DesktopSession) { s.ExpiresAt = "2099-12-14T1:00:00Z" },
		func(s *v1.DesktopSession) { s.ExpiresAt = "2099-12-14T12:00:00,25Z" },
		func(s *v1.DesktopSession) { s.ExpiresAt = "2099-12-14T12:00:00.1234567890Z" },
		func(s *v1.DesktopSession) { s.ExpiresAt = "2099-02-29T12:00:00Z" },
	} {
		s := initialSession(profile)
		s.Displays = offer(profile).Displays
		mutate(&s)
		checkValue(&v1.DesktopSession{}, s, false)
		checkListing(s, false)
	}
	s := initialSession(profile)
	s.Displays = d.Displays
	s.ExpiresAt = "2096-02-29T23:59:59.123456789+23:59"
	checkValue(&v1.DesktopSession{}, s, true)
	s.Control.Mode, s.ControlOwner, s.ControlEpoch = "manual", "manual", 2
	checkListing(s, true)
	// Legacy entries have no negotiated lease or mapping constraints.
	s.ID, s.Bound, s.ControlOwner, s.ControlEpoch = "legacy", nil, "", 0
	s.Control.Token = "legacy"
	d.Desktops = append(d.Desktops, s)
	checkValue(&v1.DesktopDiscovery{}, d, true)
}
