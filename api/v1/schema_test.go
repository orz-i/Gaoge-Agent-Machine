package v1_test

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

type schemaDoc struct {
	Schema string                    `json:"$schema"`
	Defs   map[string]schemaDefEntry `json:"$defs"`
	Limits map[string]int            `json:"x-gam-limits"`
}

type schemaDefEntry struct {
	Type                 any                       `json:"type"`
	Ref                  string                    `json:"$ref"`
	Enum                 []string                  `json:"enum"`
	Required             []string                  `json:"required"`
	Properties           map[string]schemaDefEntry `json:"properties"`
	AdditionalProperties *bool                     `json:"additionalProperties"`
	Items                *schemaDefEntry           `json:"items"`
	MaxItems             *int                      `json:"maxItems"`
	Minimum              *int                      `json:"minimum"`
	Maximum              *int                      `json:"maximum"`
	MinLength            int                       `json:"minLength"`
	MaxLength            *int                      `json:"maxLength"`
	Format               string                    `json:"format"`
	Const                any                       `json:"const"`
	Pattern              string                    `json:"pattern"`
	MaxProperties        *int                      `json:"maxProperties"`
	MinItems             int                       `json:"minItems"`
	UniqueItems          bool                      `json:"uniqueItems"`
	Contains             *schemaDefEntry           `json:"contains"`
	If                   *schemaDefEntry           `json:"if"`
	Then                 *schemaDefEntry           `json:"then"`
	Else                 *schemaDefEntry           `json:"else"`
	Not                  *schemaDefEntry           `json:"not"`
	OneOf                []schemaDefEntry          `json:"oneOf"`
	AnyOf                []schemaDefEntry          `json:"anyOf"`
	AllOf                []schemaDefEntry          `json:"allOf"`
}

func jsonFieldNames(t reflect.Type) []string {
	var names []string
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			continue
		}
		if f.Anonymous && tag == "" && f.Type.Kind() == reflect.Struct {
			names = append(names, jsonFieldNames(f.Type)...)
			continue
		}
		name := f.Name
		if tag != "" {
			if before, _, ok := strings.Cut(tag, ","); ok {
				if before != "" {
					name = before
				}
			} else {
				name = tag
			}
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func TestSchemaMatchesExportedGoTypes(t *testing.T) {
	t.Parallel()
	var doc schemaDoc
	if err := json.Unmarshal(v1.SchemaJSON(), &doc); err != nil {
		t.Fatalf("unmarshal embedded schema.json: %v", err)
	}
	if doc.Schema != "https://json-schema.org/draft/2020-12/schema" {
		t.Fatalf("unexpected $schema: %q", doc.Schema)
	}
	if got := doc.Limits["max_screenshot_bytes"]; got != v1.MaxScreenshotBytes {
		t.Fatalf("max_screenshot_bytes = %d, want %d", got, v1.MaxScreenshotBytes)
	}

	// Verify enum definitions match Go constants.
	wantStates := []string{string(v1.Running), string(v1.Stopped)}
	if !slices.Equal(doc.Defs["State"].Enum, wantStates) {
		t.Fatalf("State enum = %v, want %v", doc.Defs["State"].Enum, wantStates)
	}
	wantOpStates := []string{
		string(v1.OperationAccepted),
		string(v1.OperationRunning),
		string(v1.OperationSucceeded),
		string(v1.OperationFailed),
		string(v1.OperationCancelled),
		string(v1.OperationUnknown),
	}
	if !slices.Equal(doc.Defs["OperationState"].Enum, wantOpStates) {
		t.Fatalf("OperationState enum = %v, want %v", doc.Defs["OperationState"].Enum, wantOpStates)
	}
	wantTunnelStates := []string{string(v1.TunnelConnecting), string(v1.TunnelConnected), string(v1.TunnelDisconnected), string(v1.TunnelStopped)}
	if !slices.Equal(doc.Defs["TunnelState"].Enum, wantTunnelStates) {
		t.Fatalf("TunnelState enum = %v, want %v", doc.Defs["TunnelState"].Enum, wantTunnelStates)
	}

	// Compare each JSON wire struct with its schema properties. The HTTP tests
	// cover desktop query parameters, PNG bodies and response headers.
	structs := []interface{}{
		v1.Entry{},
		v1.SearchFilesRequest{},
		v1.SearchFileMatch{},
		v1.SearchFilesResponse{},
		v1.PatchFileRequest{},
		v1.PatchFileResponse{},
		v1.Command{},
		v1.ProcessResult{},
		v1.TerminalSize{},
		v1.OperationRequest{},
		v1.CommandResult{},
		v1.OperationReceipt{},
		v1.OutputChunk{},
		v1.ContainerConfig{},
		v1.Machine{},
		v1.Workspace{},
		v1.CreateMachine{},
		v1.Error{},
		v1.Transfer{},
		v1.OutputEvent{},
		v1.TerminalMessage{},
		v1.ComputerSession{},
		v1.BrowserPage{},
		v1.BrowserAction{},
		v1.BrowserViewport{},
		v1.BrowserOpenRequest{},
		v1.BrowserSession{},
		v1.BrowserControlResult{},
		v1.BrowserRect{},
		v1.BrowserPoint{},
		v1.BrowserSnapshotElement{},
		v1.BrowserSnapshot{},
		v1.BrowserGesture{},
		v1.BrowserActionResult{},
		v1.DesktopCreate{},
		v1.DesktopStrictCreate{},
		v1.DesktopProfile{},
		v1.DesktopActionSpec{},
		v1.DesktopStrictAction{},
		v1.DesktopStrictControl{},
		v1.DesktopDiscovery{},
		v1.DesktopControl{},
		v1.DesktopSession{},
		v1.DesktopAction{},
		v1.DesktopAccessibilityInfo{},
		v1.DesktopUIElement{},
		v1.DesktopDisplay{},
		v1.DesktopRect{},
		v1.DesktopWindow{},
		v1.DesktopControlResult{},
		v1.DesktopSnapshot{},
		v1.DesktopActionResult{},
		v1.DesktopGesture{},
		v1.MobileDiscovery{},
		v1.MobileStrictCreate{},
		v1.MobileProfile{},
		v1.MobileActionSpec{},
		v1.MobileStrictAction{},
		v1.MobileDeviceInfo{},
		v1.MobileDisplay{},
		v1.MobileSession{},
		v1.MobileWindow{},
		v1.MobileUIElement{},
		v1.MobileSnapshot{},
		v1.MobileActionResult{},
		v1.LocalAPIStatus{},
		v1.ConnectStatus{},
		v1.LocalRoot{},
		v1.AddLocalRootRequest{},
		v1.ListLocalRootsResponse{},
	}

	for _, sample := range structs {
		rt := reflect.TypeOf(sample)
		def, ok := doc.Defs[rt.Name()]
		if !ok {
			t.Fatalf("schema.json missing $defs.%s", rt.Name())
		}
		want := jsonFieldNames(rt)
		got := make([]string, 0, len(def.Properties))
		for k := range def.Properties {
			got = append(got, k)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("$defs.%s properties = %v, want %v", rt.Name(), got, want)
		}
	}

	// Verify real json.Marshal output of populated core wire values satisfies
	// schema.json required keys and emits no undocumented properties.
	now := time.Now().UTC().Truncate(time.Second)
	exitZero := 0
	samples := []interface{}{
		v1.LocalAPIStatus{Listening: true, Address: "127.0.0.1:43123"},
		v1.ConnectStatus{Version: 1, InstanceID: "instance-1", PID: 42, ProcessRunning: true, LocalAPI: v1.LocalAPIStatus{Listening: true, Address: "127.0.0.1:43123"}, TunnelState: v1.TunnelConnected, StartedAt: now, UpdatedAt: now},
		v1.LocalRoot{ID: "local-root-0123456789abcdef", Name: "project", Path: "/tmp/project", Default: false, CreatedAt: now},
		v1.AddLocalRootRequest{Path: "/tmp/project", Name: "project"},
		v1.ListLocalRootsResponse{Roots: []v1.LocalRoot{{ID: "local", Name: "workspace", Path: "/tmp/workspace", Default: true, CreatedAt: now}}},
		v1.Entry{Name: "a.txt", Directory: false, Mode: "-rw-r--r--", Size: 12},
		v1.SearchFilesRequest{Query: "hello", Glob: "*.go", Path: "src", IgnoreCase: true, MaxResults: 10, Regex: true, WholeWord: true, ContextLines: 2},
		v1.SearchFileMatch{Path: "src/main.go", Line: 1, Text: "hello", Before: []string{"before"}, After: []string{"after"}},
		v1.SearchFilesResponse{Matches: []v1.SearchFileMatch{}, Truncated: false},
		v1.PatchFileRequest{Path: "a.txt", OldText: "hello", NewText: "", ReplaceAll: true, IfMatchSHA256: strings.Repeat("a", 64)},
		v1.PatchFileResponse{Path: "a.txt", Replacements: 1, Bytes: 0, SHA256: strings.Repeat("a", 64)},
		v1.Command{Args: []string{"echo", "hi"}, Dir: "sub"},
		v1.TerminalSize{Rows: 24, Cols: 80},
		v1.ProcessResult{StartedAt: now, FinishedAt: now, ExitCode: 0, Cancelled: false},
		v1.OperationRequest{Command: v1.Command{Args: []string{"ls"}, Dir: ""}, Input: []byte("in")},
		v1.OperationRequest{Commands: []v1.Command{{Args: []string{"ls"}}, {Args: []string{"pwd"}}}, TimeoutMS: 100, ContinueOnError: true},
		v1.CommandResult{Index: 0, State: v1.OperationSucceeded, StartedAt: now, FinishedAt: now, ExitCode: &exitZero, Signal: "signal", Error: "error", Stdout: "out", Stderr: "err", StdoutTruncated: true, StderrTruncated: true},
		v1.Transfer{Bytes: 1, SHA256: strings.Repeat("a", 64)},
		v1.OperationReceipt{
			ID:         "op-1",
			MachineID:  "m-1",
			Generation: "g-1",
			State:      v1.OperationSucceeded,
			AcceptedAt: now,
			StartedAt:  now,
			FinishedAt: now,
			ExitCode:   &exitZero,
			Results:    []v1.CommandResult{{Index: 0, State: v1.OperationSucceeded, StartedAt: now, FinishedAt: now, ExitCode: &exitZero, Stdout: "out", Stderr: "err"}},
		},
		v1.OutputChunk{Data: []byte("out"), NextOffset: 3, Complete: true},
		v1.Machine{
			ID:        "m-1",
			Backend:   "docker",
			State:     v1.Running,
			Workspace: "gam-workspace-0123456789abcdef0123456789abcdef",
			Terminal:  false,
			Browser:   false,
			Desktop:   false,
		},
		v1.Workspace{ID: "gam-workspace-0123456789abcdef0123456789abcdef"},
	}

	for _, sample := range samples {
		rt := reflect.TypeOf(sample)
		def := doc.Defs[rt.Name()]
		raw, err := json.Marshal(sample)
		if err != nil {
			t.Fatalf("marshal %s: %v", rt.Name(), err)
		}
		var obj map[string]interface{}
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatalf("unmarshal %s object: %v", rt.Name(), err)
		}
		for _, req := range def.Required {
			if _, ok := obj[req]; !ok {
				t.Fatalf("%s marshaled JSON missing required property %q: %s", rt.Name(), req, string(raw))
			}
		}
		for k := range obj {
			if _, ok := def.Properties[k]; !ok {
				t.Fatalf("%s marshaled JSON emitted undocumented property %q: %s", rt.Name(), k, string(raw))
			}
		}
	}
}

// validateExtensionSchema checks the subset used by the extension fixtures
// without adding a runtime dependency to the protocol package.
func validateExtensionSchema(doc schemaDoc, rule schemaDefEntry, value any) error {
	if rule.Ref != "" {
		def, ok := doc.Defs[strings.TrimPrefix(rule.Ref, "#/$defs/")]
		if !ok {
			return fmt.Errorf("unknown reference %q", rule.Ref)
		}
		if err := validateExtensionSchema(doc, def, value); err != nil {
			return err
		}
	}
	if err := validateSchemaConditions(doc, rule, value); err != nil {
		return err
	}
	if rule.Const != nil && !reflect.DeepEqual(rule.Const, value) {
		return fmt.Errorf("expected %v", rule.Const)
	}
	// Conditional subschemas can constrain properties, items and values without
	// repeating the type already checked by their enclosing definition.
	if rule.Type == nil {
		switch value.(type) {
		case map[string]any:
			rule.Type = "object"
		case []any:
			rule.Type = "array"
		case string:
			rule.Type = "string"
		case float64:
			rule.Type = "number"
		default:
			return nil
		}
	}
	switch rule.Type {
	case "object":
		obj, ok := value.(map[string]any)
		if !ok {
			return fmt.Errorf("expected object, got %T", value)
		}
		if rule.MaxProperties != nil && len(obj) > *rule.MaxProperties {
			return fmt.Errorf("too many properties")
		}
		for _, name := range rule.Required {
			if _, ok := obj[name]; !ok {
				return fmt.Errorf("missing %s", name)
			}
		}
		for name, field := range obj {
			property, ok := rule.Properties[name]
			if !ok {
				if rule.AdditionalProperties != nil && !*rule.AdditionalProperties {
					return fmt.Errorf("unexpected %s", name)
				}
				continue
			}
			if err := validateExtensionSchema(doc, property, field); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
		}
	case "array":
		items, ok := value.([]any)
		if !ok || len(items) < rule.MinItems || rule.MaxItems != nil && len(items) > *rule.MaxItems {
			return fmt.Errorf("invalid array")
		}
		found := rule.Contains == nil
		for i, item := range items {
			if rule.Items != nil {
				if err := validateExtensionSchema(doc, *rule.Items, item); err != nil {
					return err
				}
			}
			if !found && validateExtensionSchema(doc, *rule.Contains, item) == nil {
				found = true
			}
			if rule.UniqueItems && slices.ContainsFunc(items[:i], func(v any) bool { return reflect.DeepEqual(v, item) }) {
				return fmt.Errorf("duplicate array item")
			}
		}
		if !found {
			return fmt.Errorf("missing required array item")
		}
	case "boolean":
		if _, ok := value.(bool); !ok {
			return fmt.Errorf("expected boolean, got %T", value)
		}
	case "integer":
		n, ok := value.(float64)
		if !ok || n != math.Trunc(n) || rule.Minimum != nil && n < float64(*rule.Minimum) || rule.Maximum != nil && n > float64(*rule.Maximum) {
			return fmt.Errorf("invalid integer")
		}
	case "number":
		n, ok := value.(float64)
		if !ok || math.IsNaN(n) || math.IsInf(n, 0) || rule.Minimum != nil && n < float64(*rule.Minimum) || rule.Maximum != nil && n > float64(*rule.Maximum) {
			return fmt.Errorf("invalid number")
		}
	case "string":
		text, ok := value.(string)
		length := utf8.RuneCountInString(text)
		if !ok || length < rule.MinLength || rule.MaxLength != nil && length > *rule.MaxLength || len(rule.Enum) > 0 && !slices.Contains(rule.Enum, text) {
			return fmt.Errorf("invalid string")
		}
		if rule.Pattern != "" && !regexp.MustCompile(rule.Pattern).MatchString(text) {
			return fmt.Errorf("string violates %s", rule.Pattern)
		}
		if rule.Format == "date-time" {
			if _, err := time.Parse(time.RFC3339Nano, text); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unsupported extension schema type %v", rule.Type)
	}
	return nil
}

func validateSchemaConditions(doc schemaDoc, rule schemaDefEntry, value any) error {
	for _, cond := range rule.AllOf {
		if err := validateExtensionSchema(doc, cond, value); err != nil {
			return err
		}
	}
	if rule.Not != nil && validateExtensionSchema(doc, *rule.Not, value) == nil {
		return fmt.Errorf("matched forbidden schema")
	}
	if rule.If != nil {
		branch := rule.Then
		if validateExtensionSchema(doc, *rule.If, value) != nil {
			branch = rule.Else
		}
		if branch != nil {
			if err := validateExtensionSchema(doc, *branch, value); err != nil {
				return err
			}
		}
	}
	count := func(options []schemaDefEntry) int {
		matches := 0
		for _, option := range options {
			if validateExtensionSchema(doc, option, value) == nil {
				matches++
			}
		}
		return matches
	}
	if rule.OneOf != nil && count(rule.OneOf) != 1 || rule.AnyOf != nil && count(rule.AnyOf) == 0 {
		return fmt.Errorf("schema alternatives did not match")
	}
	return nil
}

func TestOperationExtensionsSchema(t *testing.T) {
	t.Parallel()
	var doc schemaDoc
	if err := json.Unmarshal(v1.SchemaJSON(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Limits["max_command_result_output_bytes"] != 16384 {
		t.Fatalf("command result output limit: %v", doc.Limits)
	}
	resultDef := doc.Defs["CommandResult"]
	if resultDef.AdditionalProperties == nil || *resultDef.AdditionalProperties || !slices.Equal(resultDef.Required, []string{"index", "state", "started_at", "finished_at"}) {
		t.Fatalf("CommandResult object contract: %+v", resultDef)
	}
	results := doc.Defs["OperationReceipt"].Properties["results"]
	if results.MaxItems == nil || *results.MaxItems != 16 || results.Items == nil || results.Items.Ref != "#/$defs/CommandResult" {
		t.Fatalf("receipt results contract: %+v", results)
	}
	minimal := `{"index":0,"state":"succeeded","started_at":"2026-12-11T00:00:00Z","finished_at":"2026-12-11T00:00:01Z"}`
	full := strings.TrimSuffix(minimal, "}") + `,"exit_code":0,"signal":"SIGTERM","error":"diagnostic","stdout":"out","stderr":"err","stdout_truncated":true,"stderr_truncated":false}`
	for _, tc := range []struct {
		name  string
		rule  schemaDefEntry
		body  string
		valid bool
	}{
		{"continue true", doc.Defs["OperationRequest"].Properties["continue_on_error"], `true`, true},
		{"continue false", doc.Defs["OperationRequest"].Properties["continue_on_error"], `false`, true},
		{"continue string", doc.Defs["OperationRequest"].Properties["continue_on_error"], `"true"`, false},
		{"continue number", doc.Defs["OperationRequest"].Properties["continue_on_error"], `1`, false},
		{"continue null", doc.Defs["OperationRequest"].Properties["continue_on_error"], `null`, false},
		{"continue object", doc.Defs["OperationRequest"].Properties["continue_on_error"], `{}`, false},
		{"results minimal", results, `[` + minimal + `]`, true},
		{"results full", results, `[` + full + `]`, true},
		{"results empty", results, `[]`, true},
		{"results maximum", results, `[` + strings.TrimSuffix(strings.Repeat(minimal+",", 16), ",") + `]`, true},
		{"results too many", results, `[` + strings.TrimSuffix(strings.Repeat(minimal+",", 17), ",") + `]`, false},
		{"results object", results, minimal, false},
		{"results null", results, `null`, false},
		{"result null", results, `[null]`, false},
		{"missing index", results, `[` + strings.Replace(minimal, `"index":0,`, "", 1) + `]`, false},
		{"missing state", results, `[` + strings.Replace(minimal, `"state":"succeeded",`, "", 1) + `]`, false},
		{"missing start", results, `[` + strings.Replace(minimal, `"started_at":"2026-12-11T00:00:00Z",`, "", 1) + `]`, false},
		{"missing finish", results, `[` + strings.Replace(minimal, `,"finished_at":"2026-12-11T00:00:01Z"`, "", 1) + `]`, false},
		{"invalid state", results, `[` + strings.Replace(minimal, "succeeded", "invalid", 1) + `]`, false},
		{"negative index", results, `[` + strings.Replace(minimal, `"index":0`, `"index":-1`, 1) + `]`, false},
		{"fractional index", results, `[` + strings.Replace(minimal, `"index":0`, `"index":0.5`, 1) + `]`, false},
		{"invalid timestamp", results, `[` + strings.Replace(minimal, "2026-12-11T00:00:00Z", "yesterday", 1) + `]`, false},
		{"exit code string", results, `[` + strings.Replace(full, `"exit_code":0`, `"exit_code":"0"`, 1) + `]`, false},
		{"stdout number", results, `[` + strings.Replace(full, `"stdout":"out"`, `"stdout":1`, 1) + `]`, false},
		{"truncated string", results, `[` + strings.Replace(full, `"stderr_truncated":false`, `"stderr_truncated":"false"`, 1) + `]`, false},
		{"unknown result field", results, `[` + strings.TrimSuffix(minimal, "}") + `,"extra":true}]`, false},
		{"maximum stdout", results, `[` + strings.Replace(full, `"out"`, `"`+strings.Repeat("x", 16384)+`"`, 1) + `]`, true},
		{"oversized stdout", results, `[` + strings.Replace(full, `"out"`, `"`+strings.Repeat("x", 16385)+`"`, 1) + `]`, false},
		{"oversized stderr", results, `[` + strings.Replace(full, `"err"`, `"`+strings.Repeat("x", 16385)+`"`, 1) + `]`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var value any
			if err := json.Unmarshal([]byte(tc.body), &value); err != nil {
				t.Fatal(err)
			}
			if err := validateExtensionSchema(doc, tc.rule, value); (err == nil) != tc.valid {
				t.Fatalf("valid = %t, want %t: %v", err == nil, tc.valid, err)
			}
		})
	}
}

func TestV1ExtensionsPreserveLegacyJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		value any
		want  string
	}{
		{v1.OperationRequest{Command: v1.Command{Args: []string{"echo", "hi"}}, Input: []byte("in")}, `{"command":{"Args":["echo","hi"],"Dir":""},"input":"aW4="}`},
		{v1.SearchFilesRequest{Query: "needle"}, `{"query":"needle"}`},
		{v1.SearchFileMatch{Path: "file", Line: 1, Text: "needle"}, `{"path":"file","line":1,"text":"needle"}`},
		{v1.PatchFileRequest{Path: "file", OldText: "old", NewText: "new"}, `{"path":"file","old_text":"old","new_text":"new"}`},
		{v1.PatchFileResponse{Path: "file", Replacements: 1, Bytes: 3}, `{"path":"file","replacements":1,"bytes":3}`},
		{v1.Transfer{Bytes: 3}, `{"bytes":3}`},
		{v1.DesktopCreate{}, `{}`},
		{v1.DesktopCreate{Width: 800, Height: 600}, `{"width":800,"height":600}`},
		{v1.DesktopControl{Mode: "agent", Token: "t1"}, `{"mode":"agent","token":"t1"}`},
		{v1.DesktopAction{Kind: "click", ControlToken: "t1"}, `{"control_token":"t1","kind":"click"}`},
		{v1.DesktopSession{Control: v1.DesktopControl{Mode: "agent"}}, `{"id":"","machine_id":"","kind":"","expires_at":"","control":{"mode":"agent","token":""}}`},
		{v1.DesktopActionResult{OK: true}, `{"ok":true,"controlOwner":"","controlEpoch":0,"observationNeeded":false,"displayId":"","width":0,"height":0}`},
		{v1.Error{Code: "outcome_unknown", Message: "timeout"}, `{"code":"outcome_unknown","message":"timeout"}`},
	} {
		data, err := json.Marshal(tc.value)
		if err != nil || string(data) != tc.want {
			t.Errorf("legacy %T JSON: %s, %v; want %s", tc.value, data, err, tc.want)
		}
	}
}

func TestHostDesktopSchemaContracts(t *testing.T) {
	var doc schemaDoc
	if err := json.Unmarshal(v1.SchemaJSON(), &doc); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"DesktopCreate", `{}`, true},
		{"DesktopCreate", `{"displayId":"display-2"}`, true},
		{"DesktopCreate", `{"width":1280,"height":720}`, true},
		{"DesktopCreate", `{"width":0}`, false},
		{"DesktopCreate", `{"height":-1}`, false},
		{"DesktopAction", `{"kind":"click"}`, true},
		{"DesktopAction", `{"kind":"hotkey","keys":["Ctrl","C"]}`, true},
		{"DesktopAction", `{"kind":"select_display","displayId":"display-2"}`, true},
		{"DesktopAction", `{"kind":"click","control_token":"legacy"}`, true},
		{"DesktopAction", `{"kind":"invoke","ref":"e1","mode":"accessibility"}`, true},
		{"DesktopAction", `{"kind":"set_value","ref":"e2","text":"Hello 中文","mode":"background"}`, true},
		{"DesktopAction", `{"kind":"toggle","ref":"e3","mode":"auto"}`, true},
		{"DesktopAction", `{"kind":"click","coordSpace":"normalized","x":0.5,"y":0.25}`, true},
		{"DesktopAction", `{"kind":"drag","coordSpace":"normalized_1000","x":100,"y":200,"endX":800,"endY":900}`, true},
		{"DesktopAction", `{"kind":"click","coordSpace":"screen","x":-1280,"y":720}`, true},
		{"DesktopAction", `{"kind":"click","coordSpace":"invalid","x":10,"y":20}`, false},
		{"DesktopAction", `{"kind":"click","mode":"unknown"}`, false},
		{"DesktopAction", `{"kind":"unknown"}`, false},
		{"DesktopGesture", `{"actionId":"a1","kind":"click","phase":"target","coordSpace":"normalized","point":{"x":0.5,"y":0.5},"timestamp":"2026-12-13T12:00:00Z"}`, true},
		{"DesktopGesture", `{"actionId":"a1","kind":"click","phase":"target","coordSpace":"invalid","timestamp":"2026-12-13T12:00:00Z"}`, false},
	} {
		var body any
		if err := json.Unmarshal([]byte(tc.body), &body); err != nil {
			t.Fatal(err)
		}
		if err := validateExtensionSchema(doc, doc.Defs[tc.name], body); (err == nil) != tc.valid {
			t.Errorf("%s %s: %v", tc.name, tc.body, err)
		}
	}
	for _, sample := range []any{
		v1.DesktopSession{ComputerSession: v1.ComputerSession{ID: "session", MachineID: "local", Kind: "desktop", ExpiresAt: "2026-12-13T12:00:00Z"}, Control: v1.DesktopControl{Mode: "agent", Token: "legacy"}},
		v1.DesktopDisplay{ID: "display-2", Name: "DISPLAY2", X: -2560, Width: 2560, Height: 1440, DPI: 144, ScaleFactor: 1.5},
		v1.DesktopRect{Width: 640, Height: 480},
		v1.DesktopWindow{ID: "0x123", Title: "Fixture", Bounds: v1.DesktopRect{}},
		v1.DesktopAccessibilityInfo{Supported: true, Engine: "atspi", BackgroundDispatch: true},
		v1.DesktopUIElement{Ref: "e1", Role: "button", Enabled: true, Actions: []string{"invoke", "focus"}, Bounds: v1.DesktopRect{Width: 80, Height: 30}, NormBounds: &v1.DesktopRect{X: 0, Y: 0, Width: 32, Height: 21}},
		v1.DesktopSnapshot{ObservationID: "observation-1", ControlOwner: "agent", ControlEpoch: 1, Displays: []v1.DesktopDisplay{}, Windows: []v1.DesktopWindow{}},
		v1.DesktopActionResult{OK: true, Method: "accessibility", ControlOwner: "agent", ControlEpoch: 1},
		v1.DesktopControlResult{ID: "session", ControlOwner: "manual", ControlEpoch: 2, ObservationNeeded: true},
		v1.DesktopGesture{ActionID: "action-1", Kind: "type", Label: "type", Phase: "completed", CoordSpace: "normalized", Point: &v1.BrowserPoint{X: 0.5, Y: 0.25}, BBox: &v1.BrowserRect{X: 0.1, Y: 0.2, Width: 0.3, Height: 0.4}, Timestamp: "2026-12-13T12:00:00Z"},
	} {
		data, err := json.Marshal(sample)
		if err != nil {
			t.Fatal(err)
		}
		var body any
		if err := json.Unmarshal(data, &body); err != nil {
			t.Fatal(err)
		}
		name := reflect.TypeOf(sample).Name()
		if err := validateExtensionSchema(doc, doc.Defs[name], body); err != nil {
			t.Errorf("%s: %s: %v", name, data, err)
		}
	}
}
