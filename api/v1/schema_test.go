package v1_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

type schemaDoc struct {
	Schema string                    `json:"$schema"`
	Defs   map[string]schemaDefEntry `json:"$defs"`
}

type schemaDefEntry struct {
	Type       string                 `json:"type"`
	Enum       []string               `json:"enum"`
	Required   []string               `json:"required"`
	Properties map[string]interface{} `json:"properties"`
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

	// Verify every exported wire struct matches its schema.json property set exactly.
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
		v1.DesktopCreate{},
		v1.DesktopControl{},
		v1.DesktopSession{},
		v1.DesktopAction{},
		v1.LocalAPIStatus{},
		v1.ConnectStatus{},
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
		v1.OperationRequest{Commands: []v1.Command{{Args: []string{"ls"}}, {Args: []string{"pwd"}}}, TimeoutMS: 100},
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
	} {
		data, err := json.Marshal(tc.value)
		if err != nil || string(data) != tc.want {
			t.Errorf("legacy %T JSON: %s, %v; want %s", tc.value, data, err, tc.want)
		}
	}
}
