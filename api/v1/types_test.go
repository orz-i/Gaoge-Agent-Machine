package v1_test

import (
	"encoding/json"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func TestOperationReceiptTerminal(t *testing.T) {
	t.Parallel()
	cases := []struct {
		state    v1.OperationState
		terminal bool
	}{
		{v1.OperationAccepted, false},
		{v1.OperationRunning, false},
		{v1.OperationSucceeded, true},
		{v1.OperationFailed, true},
		{v1.OperationCancelled, true},
		{v1.OperationUnknown, false},
	}
	for _, tc := range cases {
		r := v1.OperationReceipt{State: tc.state}
		if got := r.Terminal(); got != tc.terminal {
			t.Fatalf("state %q Terminal() = %v, want %v", tc.state, got, tc.terminal)
		}
	}
}

func TestCreateMachineContainerConfig(t *testing.T) {
	t.Parallel()
	req := v1.CreateMachine{
		Image:       "gaoge-agent-machine:dev",
		Workspace:   "gam-workspace-0123456789abcdef0123456789abcdef",
		NanoCPUs:    500_000_000,
		Memory:      256 << 20,
		PidsLimit:   64,
		NetworkMode: "none",
		TmpfsSize:   16 << 20,
		ShmSize:     16 << 20,
	}
	cfg := req.ContainerConfig()
	if cfg.Image != req.Image || cfg.Workspace != req.Workspace || cfg.NanoCPUs != req.NanoCPUs ||
		cfg.Memory != req.Memory || cfg.PidsLimit != req.PidsLimit || cfg.NetworkMode != req.NetworkMode ||
		cfg.TmpfsSize != req.TmpfsSize || cfg.ShmSize != req.ShmSize {
		t.Fatalf("ContainerConfig() = %+v, want fields matching %+v", cfg, req)
	}
}

func TestProtocolJSONRoundTrip(t *testing.T) {
	t.Parallel()
	exit := 7
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	event := v1.OutputEvent{
		Stream: "stdout",
		Chunk:  &v1.OutputChunk{Data: []byte("hello"), NextOffset: 5, Complete: true},
		Receipt: &v1.OperationReceipt{
			ID:         "job-1",
			MachineID:  "local",
			Generation: "gen-1",
			State:      v1.OperationFailed,
			AcceptedAt: now,
			StartedAt:  now,
			FinishedAt: now,
			ExitCode:   &exit,
		},
	}
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshal OutputEvent: %v", err)
	}
	var got v1.OutputEvent
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal OutputEvent: %v", err)
	}
	if got.Stream != "stdout" || got.Chunk == nil || string(got.Chunk.Data) != "hello" ||
		got.Receipt == nil || got.Receipt.ExitCode == nil || *got.Receipt.ExitCode != 7 {
		t.Fatalf("unexpected round-trip OutputEvent: %+v", got)
	}
}

func TestMachineEnvironmentFieldsAreOptional(t *testing.T) {
	t.Parallel()
	var legacy v1.Machine
	if err := json.Unmarshal([]byte(`{"id":"local","backend":"local","state":"running","workspace":"local","terminal":true,"browser":false,"desktop":false}`), &legacy); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		machine v1.Machine
	}{
		{name: "legacy", machine: legacy},
		{name: "with environment", machine: v1.Machine{OS: "windows", Arch: "amd64", DefaultShell: "powershell.exe"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := json.Marshal(tc.machine)
			if err != nil {
				t.Fatal(err)
			}
			var object map[string]json.RawMessage
			if err := json.Unmarshal(data, &object); err != nil {
				t.Fatal(err)
			}
			for key, want := range map[string]string{"os": tc.machine.OS, "arch": tc.machine.Arch, "defaultShell": tc.machine.DefaultShell} {
				raw, present := object[key]
				if want == "" {
					if present {
						t.Errorf("empty %s must be omitted", key)
					}
					continue
				}
				var got string
				if err := json.Unmarshal(raw, &got); err != nil || got != want {
					t.Errorf("%s = %q, want %q (error=%v)", key, got, want, err)
				}
			}
		})
	}
}
