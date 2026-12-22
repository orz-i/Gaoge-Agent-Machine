package v1_test

import (
	"encoding/json"
	"strings"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func TestConnectStatusRequiresOperationRevision(t *testing.T) {
	const body = `{"version":1,"instance_id":"fixture","pid":42,"process_running":true,"local_api":{"listening":true,"address":"127.0.0.1:54321"},"tunnel_state":"connected","started_at":"2026-12-21T00:00:00Z","updated_at":"2026-12-21T00:00:01Z"}`
	for _, tc := range []struct {
		name, field string
		ok          bool
	}{
		{"current", `"operation_revision":2,`, true},
		{"missing", "", false},
		{"old", `"operation_revision":1,`, false},
		{"future", `"operation_revision":3,`, false},
		{"type", `"operation_revision":"2",`, false},
		{"null", `"operation_revision":null,`, false},
		{"case", `"Operation_Revision":2,`, false},
		{"duplicate", `"operation_revision":2,"operation_revision":2,`, false},
		{"case overlap", `"OPERATION_REVISION":2,"operation_revision":2,`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got v1.ConnectStatus
			err := json.Unmarshal([]byte(strings.Replace(body, "{", "{"+tc.field, 1)), &got)
			if (err == nil) != tc.ok || tc.ok && (got.OperationRevision != v1.OperationWireRevision || got.Version != 1) {
				t.Fatalf("decoded %+v, %v", got, err)
			}
		})
	}
}

func TestOperationProtocolRequiresExactRevision(t *testing.T) {
	for _, raw := range []string{
		`{}`, `{"operation_revision":null}`, `{"operation_revision":"2"}`,
		`{"operation_revision":1}`, `{"operation_revision":3}`,
		`{"OPERATION_REVISION":2}`, `{"operation_revision":2,"operation_revision":2}`,
		`{"operation_revision":2,"extra":"unknown"}`,
	} {
		var report v1.OperationProtocol
		if err := json.Unmarshal([]byte(raw), &report); err == nil || report.OperationRevision != 0 {
			t.Errorf("invalid protocol accepted: %s", raw)
		}
	}
	var report v1.OperationProtocol
	if err := json.Unmarshal([]byte(`{"operation_revision":2}`), &report); err != nil || report.OperationRevision != v1.OperationWireRevision {
		t.Fatalf("current revision: %+v, %v", report, err)
	}
}
