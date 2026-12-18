package v1_test

import (
	"encoding/json"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func TestMobileSchemaContracts(t *testing.T) {
	t.Parallel()
	var doc schemaDoc
	if err := json.Unmarshal(v1.SchemaJSON(), &doc); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name  string
		body  string
		valid bool
	}{
		{
			name:  "MobileStrictCreate",
			body:  `{"width":1080,"height":2400,"require":{"target":"managed","inputPolicy":"isolated","privilegeTier":"app_sandbox","allowedPackages":["com.example.app"],"observations":["screenshot"],"actions":[{"kind":"tap","coordSpace":"frame"}]}}`,
			valid: true,
		},
		{
			name:  "MobileStrictCreate",
			body:  `{"width":1080,"height":2400,"require":{"target":"managed","inputPolicy":"shared","privilegeTier":"app_sandbox","allowedPackages":["com.example.app"],"observations":["screenshot"],"actions":[{"kind":"tap","coordSpace":"frame"}]}}`,
			valid: true,
		},
		{
			name:  "MobileStrictCreate",
			body:  `{"displayId":"display-1","require":{"target":"interactive","inputPolicy":"read_only","privilegeTier":"app_sandbox","observations":["windows","tree"],"actions":[]}}`,
			valid: true,
		},
		{
			name:  "MobileStrictCreate",
			body:  `{"width":239,"height":240,"require":{"target":"managed","inputPolicy":"isolated","privilegeTier":"app_sandbox","observations":["screenshot"],"actions":[{"kind":"tap","coordSpace":"frame"}]}}`,
			valid: false,
		},
		{
			name:  "MobileStrictCreate",
			body:  `{"displayId":"display-1","width":1080,"require":{"target":"interactive","inputPolicy":"read_only","privilegeTier":"app_sandbox","observations":["windows","tree"],"actions":[]}}`,
			valid: false,
		},
		{
			name:  "MobileStrictAction",
			body:  `{"kind":"swipe","coordSpace":"frame","startX":0,"startY":1,"endX":2,"endY":3,"durationMs":100,"control_token":"lease-1","expectedEpoch":1,"observationId":"observation-1"}`,
			valid: true,
		},
		{
			name:  "MobileStrictAction",
			body:  `{"kind":"type","textChannel":"bad","text":"x","control_token":"lease-1","expectedEpoch":1,"observationId":"observation-1"}`,
			valid: false,
		},
		{
			name:  "MobileStrictAction",
			body:  `{"kind":"settings_put","namespace":"secure","settingKey":"screen_brightness","settingValue":"0","control_token":"lease-1","expectedEpoch":1,"observationId":"observation-1"}`,
			valid: true,
		},
		{
			name:  "MobileStrictAction",
			body:  `{"kind":"settings_put","settingKey":"screen_brightness","settingValue":"0","control_token":"lease-1","expectedEpoch":1,"observationId":"observation-1"}`,
			valid: false,
		},
		{
			name:  "MobileStrictAction",
			body:  `{"kind":"settings_put","namespace":"global","settingKey":"screen/brightness","settingValue":"0","control_token":"lease-1","expectedEpoch":1,"observationId":"observation-1"}`,
			valid: false,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var raw any
			if err := json.Unmarshal([]byte(test.body), &raw); err != nil {
				t.Fatal(err)
			}
			rule := doc.Defs[test.name]
			schemaErr := validateExtensionSchema(doc, rule, raw)
			var wireErr error
			switch test.name {
			case "MobileStrictCreate":
				var value v1.MobileStrictCreate
				wireErr = v1.DecodeMobileJSON([]byte(test.body), &value)
			case "MobileStrictAction":
				var value v1.MobileStrictAction
				wireErr = v1.DecodeMobileJSON([]byte(test.body), &value)
			case "MobileSession":
				var value v1.MobileSession
				wireErr = v1.DecodeMobileJSON([]byte(test.body), &value)
			}
			if (schemaErr == nil) != test.valid || (wireErr == nil) != test.valid {
				t.Fatalf("want valid=%v, schema=%v, wire=%v: %v", test.valid, schemaErr, wireErr, test.body)
			}
		})
	}
}

func TestMobileSessionSharedChannelsSchema(t *testing.T) {
	t.Parallel()
	var doc schemaDoc
	if err := json.Unmarshal(v1.SchemaJSON(), &doc); err != nil {
		t.Fatal(err)
	}
	base := `{"id":"mobile-session","machine_id":"android-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","kind":"mobile","expires_at":"2026-12-18T00:00:00Z","bound":{"target":"managed","inputPolicy":"shared","privilegeTier":"app_sandbox","allowedPackages":["com.example.app"],"observations":["screenshot"],"actions":[{"kind":"tap","coordSpace":"frame"}]},"control":{"mode":"agent","token":"lease-1"},"controlOwner":"agent","controlEpoch":1,"observationNeeded":true,"displayId":"display-1","width":1080,"height":2400,"rotation":0}`
	for _, test := range []struct {
		name  string
		body  string
		valid bool
	}{
		{name: "populated shared channels", body: base[:len(base)-1] + `,"sharedChannels":["audio","clipboard"]}`, valid: true},
		{name: "missing shared channels", body: base, valid: false},
		{name: "empty shared channels", body: base[:len(base)-1] + `,"sharedChannels":[]}`, valid: false},
		{name: "duplicate shared channels", body: base[:len(base)-1] + `,"sharedChannels":["audio","audio"]}`, valid: false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var raw any
			if err := json.Unmarshal([]byte(test.body), &raw); err != nil {
				t.Fatal(err)
			}
			schemaErr := validateExtensionSchema(doc, doc.Defs["MobileSession"], raw)
			var value v1.MobileSession
			wireErr := v1.DecodeMobileJSON([]byte(test.body), &value)
			if (schemaErr == nil) != test.valid || (wireErr == nil) != test.valid {
				t.Fatalf("want valid=%v, schema=%v, wire=%v", test.valid, schemaErr, wireErr)
			}
		})
	}
}

func TestMobileDeviceInfoOnDeviceTransportSchema(t *testing.T) {
	t.Parallel()
	var doc schemaDoc
	if err := json.Unmarshal(v1.SchemaJSON(), &doc); err != nil {
		t.Fatal(err)
	}
	body := `{"platform":"android","transport":"on_device"}`
	var raw any
	if err := json.Unmarshal([]byte(body), &raw); err != nil {
		t.Fatal(err)
	}
	if err := validateExtensionSchema(doc, doc.Defs["MobileDeviceInfo"], raw); err != nil {
		t.Fatal(err)
	}
	var device v1.MobileDeviceInfo
	if err := v1.DecodeMobileJSON([]byte(body), &device); err != nil {
		t.Fatal(err)
	}
	if device.Transport != v1.MobileTransportOnDevice || device.Validate() != nil {
		t.Fatalf("unexpected on-device device info: %+v", device)
	}
}
