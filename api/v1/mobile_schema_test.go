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
			}
			if (schemaErr == nil) != test.valid || (wireErr == nil) != test.valid {
				t.Fatalf("want valid=%v, schema=%v, wire=%v: %v", test.valid, schemaErr, wireErr, test.body)
			}
		})
	}
}
