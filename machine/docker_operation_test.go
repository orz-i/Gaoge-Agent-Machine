package machine

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

func TestDockerOperations(t *testing.T) {
	image := os.Getenv("GAM_DOCKER_GUEST_IMAGE")
	if image == "" {
		t.Skip("set GAM_DOCKER_GUEST_IMAGE to run guest operations")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	host := os.Getenv("GAM_DOCKER_HOST")
	d, err := OpenDocker(host)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { closeDockerTest(t, d) }()
	ws, err := d.CreateWorkspace(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		c, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if err = d.RemoveWorkspace(c, ws); err != nil {
			t.Error(err)
		}
	}()
	m, err := d.Create(ctx, ContainerConfig{Image: image, Workspace: ws})
	if m.ID != "" {
		defer func() {
			c, stop := context.WithTimeout(context.Background(), 10*time.Second)
			defer stop()
			if err := d.Stop(c, m.ID); err != nil {
				t.Error(err)
			}
			if err := d.Remove(c, m.ID); err != nil {
				t.Error(err)
			}
		}()
	}
	if err != nil {
		t.Fatal(err)
	}
	if err = d.Start(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	query := func(id string) func() (OperationReceipt, error) {
		return func() (OperationReceipt, error) { return d.QueryOperation(ctx, m.ID, id) }
	}
	req := OperationRequest{Commands: []Command{{Args: []string{"/bin/sh", "-c", "printf once >> count; printf first; sleep 1; printf second; cat; printf diagnostic >&2; exit 9"}}}, Input: []byte(" input")}
	r, err := d.SubmitOperation(ctx, m.ID, "once", req)
	if err != nil || r.ID != "once" {
		t.Fatalf("submit: %+v %v", r, err)
	}
	// Close the SDK connection during execution and reconnect with no
	// in-memory registry; the guest worker owns the physical process.
	if err = d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = OpenDocker(host)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := d.SubmitOperation(ctx, m.ID, "once", req); err != nil || !again.AcceptedAt.Equal(r.AcceptedAt) {
		t.Fatalf("dedupe: %+v %v", again, err)
	}
	r = waitReceipt(t, query("once"), OperationReceipt.Terminal)
	if r.State != OperationFailed || r.ExitCode == nil || *r.ExitCode != 9 {
		t.Fatalf("receipt: %+v", r)
	}
	first, err := d.ReadOperationOutput(ctx, m.ID, "once", "stdout", 0, 5)
	if err != nil || string(first.Data) != "first" || first.Complete {
		t.Fatalf("first: %+v %v", first, err)
	}
	last, err := d.ReadOperationOutput(ctx, m.ID, "once", "stdout", first.NextOffset, 64)
	if err != nil || string(last.Data) != "second input" || !last.Complete {
		t.Fatalf("last: %+v %v", last, err)
	}
	errOut, err := d.ReadOperationOutput(ctx, m.ID, "once", "stderr", 0, 64)
	if err != nil || string(errOut.Data) != "diagnostic" {
		t.Fatalf("stderr: %+v %v", errOut, err)
	}
	if _, err = d.SubmitOperation(ctx, m.ID, "once", OperationRequest{Commands: []Command{{Args: []string{"true"}}}}); !errors.Is(err, ErrOperationConflict) {
		t.Fatalf("conflict: %v", err)
	}
	check := func(id string) {
		t.Helper()
		waitReceipt(t, func() (OperationReceipt, error) {
			r, err := d.QueryOperation(ctx, m.ID, id)
			if err != nil {
				return r, err
			}
			chunk, err := d.ReadOperationOutput(ctx, m.ID, id, "stdout", 0, 64)
			if err == nil && string(chunk.Data) == "ready" {
				return r, nil
			}
			r.State = OperationAccepted
			return r, err
		}, func(r OperationReceipt) bool { return r.State == OperationRunning })
	}
	long := OperationRequest{Commands: []Command{{Args: []string{"/bin/sh", "-c", "printf ready; sleep 30; printf bad > late"}}}}
	if _, err = d.SubmitOperation(ctx, m.ID, "cancel", long); err != nil {
		t.Fatal(err)
	}
	check("cancel")
	r, err = d.CancelOperation(ctx, m.ID, "cancel")
	if err != nil || r.State != OperationCancelled || r.ExitCode == nil || *r.ExitCode != -1 {
		t.Fatalf("cancel: %+v %v", r, err)
	}
	result, err := d.Run(ctx, m.ID, Command{Args: []string{"/bin/sh", "-c", "test ! -e late && test \"$(cat count)\" = once"}}, Streams{})
	if err != nil || result.ExitCode == nil || *result.ExitCode != 0 {
		t.Fatalf("side effects: %+v %v", result, err)
	}
	old, err := d.SubmitOperation(ctx, m.ID, "interrupted", long)
	if err != nil {
		t.Fatal(err)
	}
	if old.Generation == "" {
		t.Fatal("missing generation")
	}
	check("interrupted")
	if err = d.Stop(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	if err = d.Start(ctx, m.ID); err != nil {
		t.Fatal(err)
	}
	r, err = d.QueryOperation(ctx, m.ID, "interrupted")
	if err != nil || r.State != OperationUnknown {
		t.Fatalf("interrupted: %+v %v", r, err)
	}
	if _, err = d.SubmitOperation(ctx, m.ID, "interrupted", long); !errors.Is(err, ErrOperationConflict) {
		t.Fatalf("generation reuse: %v", err)
	}
	r, err = d.QueryOperation(ctx, m.ID, "once")
	if err != nil || r.State != OperationFailed || r.ExitCode == nil || *r.ExitCode != 9 || r.Generation != old.Generation {
		t.Fatalf("preserved terminal receipt: %+v %v", r, err)
	}
	fresh, err := d.SubmitOperation(ctx, m.ID, "fresh", OperationRequest{Commands: []Command{{Args: []string{"/bin/sh", "-c", "true"}}}})
	if err != nil || fresh.Generation == "" || fresh.Generation == old.Generation {
		t.Fatalf("new guest generation: %+v %v", fresh, err)
	}
	r = waitReceipt(t, query("fresh"), OperationReceipt.Terminal)
	if r.State != OperationSucceeded {
		t.Fatalf("fresh operation: %+v", r)
	}
}

func waitReceipt(t *testing.T, query func() (OperationReceipt, error), ready func(OperationReceipt) bool) OperationReceipt {
	t.Helper()
	deadline := time.Now().Add(12 * time.Second)
	for {
		r, err := query()
		if err != nil {
			t.Fatal(err)
		}
		if ready(r) {
			return r
		}
		if time.Now().After(deadline) {
			t.Fatalf("receipt did not reach expected state: %+v", r)
		}
		time.Sleep(30 * time.Millisecond)
	}
}
