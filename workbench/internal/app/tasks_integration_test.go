package app

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func TestTerminalTaskOutputFinishesWithoutSSEWhenComplete(t *testing.T) {
	for _, complete := range []bool{true, false} {
		name := "complete"
		if !complete {
			name = "remaining output"
		}
		t.Run(name, func(t *testing.T) {
			var streams atomic.Int32
			api := &regressionWorkflowAPI{
				query: func(_ context.Context, mid, id string) (v1.OperationReceipt, error) {
					return v1.OperationReceipt{ID: id, MachineID: mid, Generation: "g1", State: v1.OperationSucceeded}, nil
				},
				output: func(_ context.Context, _, _, stream string, offset int64, limit int) (v1.OutputChunk, error) {
					if offset != 0 || limit != taskChunkSize {
						t.Errorf("read range = %d / %d", offset, limit)
					}
					data := "err"
					if stream == "stdout" {
						data = "a😀"
					}
					return v1.OutputChunk{Data: []byte(data), NextOffset: int64(len(data)), Complete: complete}, nil
				},
				events: func(_ context.Context, mid, id string, stdout, stderr int64) (OperationEvents, error) {
					streams.Add(1)
					if complete {
						return nil, errors.New("SSE unavailable")
					}
					if stdout != 5 || stderr != 3 {
						t.Errorf("SSE cursors = %d / %d", stdout, stderr)
					}
					return &regressionEvents{items: []v1.OutputEvent{
						{Stream: "stdout", Chunk: &v1.OutputChunk{Data: []byte("!"), NextOffset: 6, Complete: true}},
						{Receipt: &v1.OperationReceipt{ID: id, MachineID: mid, Generation: "g1", State: v1.OperationSucceeded}},
					}}, nil
				},
			}
			c, states := regressionController(t, api)
			target := controllerSnapshot(t, c).Target()
			if err := c.TrackTask(target, "known"); err != nil {
				t.Fatal(err)
			}
			waitSnapshot(t, states, func(s Snapshot) bool { return len(s.Tasks) == 1 && s.Tasks[0].Receipt.Terminal() && !s.Tasks[0].Busy })
			if err := c.ManageTask(target.Profile, "local/known", "output"); err != nil {
				t.Fatal(err)
			}
			s := waitSnapshot(t, states, func(s Snapshot) bool {
				return len(s.Tasks) == 1 && !s.Tasks[0].Streaming && s.Tasks[0].StdoutOffset >= 5
			})
			task, want, count := s.Tasks[0], "a😀", int32(0)
			if !complete {
				want, count = "a😀!", 1
			}
			if task.Error != "" || task.Unconfirmed || task.Stdout != want || task.Stderr != "err" || task.StdoutOffset != int64(len(want)) || task.StderrOffset != 3 || streams.Load() != count {
				t.Fatalf("observation = %+v, SSE calls = %d", task, streams.Load())
			}
		})
	}
}

func TestTaskReceiptRejectsDifferentGenerationAndPreservesObservedExit(t *testing.T) {
	exit := 23
	task := Task{ID: "task", MachineID: "local", Receipt: v1.OperationReceipt{ID: "task", Generation: "g1", State: v1.OperationFailed, ExitCode: &exit}}
	for _, r := range []v1.OperationReceipt{
		{ID: "task", Generation: "g2", State: v1.OperationSucceeded},
		{ID: "task", Generation: strings.Repeat("g", 129), State: v1.OperationSucceeded},
		{ID: "other", Generation: "g1", State: v1.OperationSucceeded},
		{ID: "task", MachineID: "other", Generation: "g1", State: v1.OperationSucceeded},
	} {
		if applyReceipt(&task, r) {
			t.Fatal("accepted mismatched receipt")
		}
	}
	for _, state := range []v1.OperationState{v1.OperationRunning, v1.OperationSucceeded} {
		if !applyReceipt(&task, v1.OperationReceipt{ID: "task", Generation: "g1", State: state}) || task.Receipt.State != v1.OperationFailed || task.Receipt.ExitCode == nil || *task.Receipt.ExitCode != 23 {
			t.Fatal("stale receipt changed an observed exit")
		}
	}
}

func TestTaskReceiptBindsLocalWorkspaceIdentity(t *testing.T) {
	// Local identities include the canonical host path, so 128 bytes is not a
	// protocol limit for either MachineID or Generation.
	workspace := "/" + strings.Repeat("workspace/", 16) + ":file-identity"
	task := Task{
		ID: "task", MachineID: "local", Unconfirmed: true,
		Receipt: v1.OperationReceipt{ID: "task", State: v1.OperationUnknown},
	}
	// A damaged/missing durable receipt can report unknown without an identity.
	if !applyReceipt(&task, task.Receipt) || !task.Unconfirmed {
		t.Fatal("unknown response prevented a later identity binding")
	}
	first := v1.OperationReceipt{ID: "task", MachineID: workspace, Generation: workspace, State: v1.OperationRunning}
	if !applyReceipt(&task, first) || !reflect.DeepEqual(task.Receipt, first) || task.Unconfirmed || task.Key() != "local/task" {
		t.Fatalf("did not bind the workspace while retaining the API route: %+v", task)
	}
	for _, tc := range []struct {
		name         string
		id, mid, gen string
	}{
		{"different operation", "other", workspace, workspace},
		{"different machine", "task", "other", workspace},
		{"different generation", "task", workspace, "other"},
		{"different workspace pair", "task", "other", "other"},
		{"routing alias", "task", "local", workspace},
		{"missing machine", "task", "", workspace},
		{"missing generation", "task", workspace, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := task
			stale := v1.OperationReceipt{ID: tc.id, MachineID: tc.mid, Generation: tc.gen, State: v1.OperationSucceeded}
			if applyReceipt(&task, stale) || !reflect.DeepEqual(task, before) {
				t.Fatalf("mismatched receipt changed the bound task: %+v", task)
			}
		})
	}
	exit := 23
	final := first
	final.State, final.ExitCode = v1.OperationFailed, &exit
	if !applyReceipt(&task, final) || !applyReceipt(&task, first) || task.Receipt.State != v1.OperationFailed || task.Receipt.ExitCode == nil || *task.Receipt.ExitCode != exit {
		t.Fatalf("later response lost the observed exit: %+v", task)
	}
}

func TestTaskReceiptFirstIdentityRejectsOtherTargets(t *testing.T) {
	for _, tc := range []struct {
		name, route, mid, gen string
	}{
		{"local mismatched pair", "local", "other", "g1"},
		{"local missing generation", "local", "workspace", ""},
		{"container different machine", "container", "other", "g1"},
		{"container workspace pair", "container", "workspace", "workspace"},
		{"container local alias", "container", "local", "g1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			task := Task{ID: "task", MachineID: tc.route}
			before := task
			if applyReceipt(&task, v1.OperationReceipt{ID: "task", MachineID: tc.mid, Generation: tc.gen, State: v1.OperationRunning}) || !reflect.DeepEqual(task, before) {
				t.Fatalf("first receipt adopted another target: %+v", task)
			}
		})
	}
}

func TestStaleSSEReceiptDoesNotConsumeChunk(t *testing.T) {
	api := &regressionWorkflowAPI{
		query: func(_ context.Context, mid, id string) (v1.OperationReceipt, error) {
			return v1.OperationReceipt{ID: id, MachineID: mid, Generation: "g1", State: v1.OperationRunning}, nil
		},
		output: func(context.Context, string, string, string, int64, int) (v1.OutputChunk, error) {
			return v1.OutputChunk{}, nil
		},
		events: func(_ context.Context, mid, id string, _, _ int64) (OperationEvents, error) {
			return &regressionEvents{items: []v1.OutputEvent{{
				Stream: "stdout", Chunk: &v1.OutputChunk{Data: []byte("stale"), NextOffset: 5},
				Receipt: &v1.OperationReceipt{ID: id, MachineID: mid, Generation: "g2", State: v1.OperationSucceeded},
			}}}, nil
		},
	}
	c, states := regressionController(t, api)
	target := controllerSnapshot(t, c).Target()
	if err := c.TrackTask(target, "known"); err != nil {
		t.Fatal(err)
	}
	waitSnapshot(t, states, func(s Snapshot) bool {
		return len(s.Tasks) == 1 && !s.Tasks[0].Busy && s.Tasks[0].Receipt.Generation == "g1"
	})
	if err := c.ManageTask(target.Profile, "local/known", "output"); err != nil {
		t.Fatal(err)
	}
	s := waitSnapshot(t, states, func(s Snapshot) bool { return len(s.Tasks) == 1 && !s.Tasks[0].Streaming && s.Tasks[0].Error != "" })
	if task := s.Tasks[0]; task.Stdout != "" || task.StdoutOffset != 0 || task.Receipt.Generation != "g1" || task.Receipt.Terminal() {
		t.Fatalf("stale event consumed output: %+v", task)
	}
}
