package v1_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

type schemaDoc struct {
	Schema string                    `json:"$schema"`
	Defs   map[string]schemaDefEntry `json:"$defs"`
}

type schemaDefEntry struct {
	Type       string                 `json:"type"`
	Enum       []string               `json:"enum"`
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

	// Verify every exported wire struct matches its schema.json property set exactly.
	structs := []interface{}{
		v1.Entry{},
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
}
