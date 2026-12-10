package machine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The same real subprocess workload exercises stdin, exits and deadlines on
// Windows and Unix without depending on shell-specific behavior.
func TestOperationBatchCommandHelper(t *testing.T) {
	index := slices.Index(os.Args, "--operation-batch-step")
	if index < 0 {
		return
	}
	args := os.Args[index+1:]
	code, err := strconv.Atoi(args[1])
	if err != nil {
		t.Fatal(err)
	}
	delay, err := time.ParseDuration(args[2])
	if err != nil {
		t.Fatal(err)
	}
	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = fmt.Fprintf(os.Stdout, "%s:%s;", args[0], input); err != nil {
		t.Fatal(err)
	}
	if args[3] != "" {
		if err = os.WriteFile(args[3], []byte("ready"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(delay)
	os.Exit(code)
}

func batchStep(t *testing.T, label string, code int, delay time.Duration, marker string) Command {
	t.Helper()
	worker, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return Command{Args: []string{worker, "-test.run=^TestOperationBatchCommandHelper$", "--", "--operation-batch-step", label, strconv.Itoa(code), delay.String(), marker}}
}

func TestOperationCommandsValidation(t *testing.T) {
	t.Parallel()
	cmd := Command{Args: []string{"program"}}
	for _, tc := range []struct {
		name string
		req  OperationRequest
		want int
	}{
		{"legacy", OperationRequest{Command: cmd}, 1},
		{"batch", OperationRequest{Commands: []Command{cmd, cmd}}, 2},
		{"maximum batch", OperationRequest{Commands: slices.Repeat([]Command{cmd}, 16)}, 16},
		{"minimum timeout", OperationRequest{Command: cmd, TimeoutMS: 100}, 1},
		{"maximum timeout", OperationRequest{Command: cmd, TimeoutMS: 600000}, 1},
		{"empty", OperationRequest{}, 0},
		{"both", OperationRequest{Command: cmd, Commands: []Command{cmd}}, 0},
		{"empty command", OperationRequest{Commands: []Command{cmd, {}}}, 0},
		{"empty executable", OperationRequest{Commands: []Command{{Args: []string{""}}}}, 0},
		{"too many", OperationRequest{Commands: slices.Repeat([]Command{cmd}, 17)}, 0},
		{"negative timeout", OperationRequest{Command: cmd, TimeoutMS: -1}, 0},
		{"short timeout", OperationRequest{Command: cmd, TimeoutMS: 99}, 0},
		{"long timeout", OperationRequest{Command: cmd, TimeoutMS: 600001}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmds, err := OperationCommands(tc.req)
			if (err != nil) != (tc.want == 0) || len(cmds) != tc.want {
				t.Fatalf("OperationCommands = %v, %v; want %d commands", cmds, err, tc.want)
			}
		})
	}
	req := OperationRequest{Commands: []Command{cmd, {Args: []string{"other"}, Dir: "sub"}}}
	normalized, err := normalizeOperation(req)
	if err != nil || normalized.Commands[0].Dir != "." || req.Commands[0].Dir != "" || normalized.Commands[1].Dir != "sub" {
		t.Fatalf("normalization changed caller or lost directories: %+v, %+v, %v", req, normalized, err)
	}
	req.Commands[1].Dir = "../escape"
	if _, err := normalizeOperation(req); !errors.Is(err, ErrInvalidPath) {
		t.Fatalf("later command path escape: %v", err)
	}
}

func TestSameOperationRecordIncludesBatchAndTimeout(t *testing.T) {
	t.Parallel()
	record := func() operationRecord {
		return operationRecord{
			Workspace: "workspace", WorkspaceID: "workspace-id", MachineID: "machine", Generation: "generation", WorkerToken: "token",
			Request: OperationRequest{Command: Command{Dir: "."}, Commands: []Command{{Args: []string{"one", "arg"}, Dir: "."}, {Args: []string{"two"}, Dir: "sub"}}, TimeoutMS: 1000, Input: []byte("input")},
		}
	}
	for _, tc := range []struct {
		name   string
		change func(*operationRecord)
		same   bool
	}{
		{"identical", func(*operationRecord) {}, true},
		{"reservation token", func(r *operationRecord) { r.WorkerToken = "other" }, true},
		{"timeout", func(r *operationRecord) { r.Request.TimeoutMS++ }, false},
		{"batch args", func(r *operationRecord) { r.Request.Commands[1].Args[0] = "other" }, false},
		{"batch dir", func(r *operationRecord) { r.Request.Commands[1].Dir = "." }, false},
		{"batch length", func(r *operationRecord) { r.Request.Commands = r.Request.Commands[:1] }, false},
		{"batch order", func(r *operationRecord) { slices.Reverse(r.Request.Commands) }, false},
		{"legacy args", func(r *operationRecord) { r.Request.Command.Args = []string{"other"} }, false},
		{"legacy dir", func(r *operationRecord) { r.Request.Command.Dir = "sub" }, false},
		{"input", func(r *operationRecord) { r.Request.Input[0]++ }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := record(), record()
			tc.change(&b)
			if sameOperationRecord(a, b) != tc.same {
				t.Fatalf("sameOperationRecord = %v; want %v", !tc.same, tc.same)
			}
		})
	}
}

func TestOperationBatchExecution(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		code  int
		bad   bool
		want  string
		state OperationState
	}{
		{"success and first stdin only", 0, false, "first:input;second:;third:;", OperationSucceeded},
		{"exit short circuit", 7, false, "first:input;second:;", OperationFailed},
		{"dispatch short circuit", 0, true, "first:input;", OperationFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workspace, dir := t.TempDir(), t.TempDir()
			if err := os.Mkdir(filepath.Join(workspace, "sub"), 0o700); err != nil {
				t.Fatal(err)
			}
			first := batchStep(t, "first", 0, 0, "first-done")
			first.Dir = "sub"
			second := batchStep(t, "second", tc.code, 0, "")
			if tc.bad {
				second = Command{Args: []string{filepath.Join(workspace, "does-not-exist")}}
			}
			req := OperationRequest{Commands: []Command{first, second, batchStep(t, "third", 0, 0, "late")}, Input: []byte("input")}
			m, err := OpenLocal(workspace)
			if err != nil {
				t.Fatal(err)
			}
			defer closeOwnedTestResource(t, m)
			w := operationWorker{dir: dir, record: operationRecord{Request: req}, receipt: OperationReceipt{ID: "batch", State: OperationAccepted}}
			if err = w.run(m); err != nil {
				t.Fatal(err)
			}
			var receipt OperationReceipt
			if err = readJSON(filepath.Join(dir, "receipt.json"), &receipt); err != nil {
				t.Fatal(err)
			}
			if receipt.State != tc.state || receipt.StartedAt.IsZero() || receipt.FinishedAt.Before(receipt.StartedAt) {
				t.Fatalf("receipt: %+v", receipt)
			}
			if tc.bad {
				if receipt.ExitCode != nil || receipt.Error == "" {
					t.Fatalf("dispatch failure receipt: %+v", receipt)
				}
			} else if receipt.ExitCode == nil || *receipt.ExitCode != tc.code {
				t.Fatalf("exit code: %+v", receipt)
			}
			firstDone, err := os.Stat(filepath.Join(workspace, "sub", "first-done"))
			if err != nil || receipt.StartedAt.After(firstDone.ModTime()) {
				t.Fatalf("receipt lost first command start: %+v, %v", receipt, err)
			}
			out, err := os.ReadFile(filepath.Join(dir, "stdout"))
			if err != nil || string(out) != tc.want {
				t.Fatalf("batch output: %q, %v; want %q", out, err, tc.want)
			}
			if tc.state == OperationFailed {
				if _, err := os.Stat(filepath.Join(workspace, "late")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("later command ran: %v", err)
				}
			}
		})
	}
}

func TestOperationTimeoutAndCancellation(t *testing.T) {
	t.Parallel()
	for _, cancelViaFile := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel=%t", cancelViaFile), func(t *testing.T) {
			workspace, dir := t.TempDir(), t.TempDir()
			timeout := 1000
			if cancelViaFile {
				timeout = 600000
			}
			req := OperationRequest{Commands: []Command{batchStep(t, "waiting", 0, 30*time.Second, "ready"), batchStep(t, "late", 0, 0, "late")}, TimeoutMS: timeout}
			m, err := OpenLocal(workspace)
			if err != nil {
				t.Fatal(err)
			}
			defer closeOwnedTestResource(t, m)
			w := operationWorker{dir: dir, record: operationRecord{Request: req}, receipt: OperationReceipt{ID: "timeout", State: OperationAccepted}}
			done := make(chan error, 1)
			go func() { done <- w.run(m) }()
			if cancelViaFile {
				deadline := time.Now().Add(10 * time.Second)
				for {
					if _, err := os.Stat(filepath.Join(workspace, "ready")); err == nil {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("workload did not start")
					}
					time.Sleep(10 * time.Millisecond)
				}
				if err := os.WriteFile(filepath.Join(dir, "cancel"), nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case err = <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(15 * time.Second):
				t.Fatal("operation failed to stop")
			}
			want := OperationFailed
			if cancelViaFile {
				want = OperationCancelled
			}
			if w.receipt.State != want || w.receipt.ExitCode == nil || *w.receipt.ExitCode != -1 {
				t.Fatalf("receipt: %+v", w.receipt)
			}
			if !cancelViaFile && w.receipt.Error != "operation timed out" {
				t.Fatalf("timeout error: %q", w.receipt.Error)
			}
			if cancelViaFile && strings.Contains(w.receipt.Error, "timed out") {
				t.Fatalf("cancel misclassified as timeout: %+v", w.receipt)
			}
			if _, err := os.Stat(filepath.Join(workspace, "late")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("later command ran: %v", err)
			}
		})
	}
}

func TestOperationTimeoutBoundsWholeBatch(t *testing.T) {
	t.Parallel()
	m, workspace := codingMachine(t, nil)
	w := operationWorker{dir: t.TempDir(), record: operationRecord{Request: OperationRequest{
		Commands:  []Command{batchStep(t, "first", 0, 1100*time.Millisecond, ""), batchStep(t, "second", 0, 1800*time.Millisecond, "second-started"), batchStep(t, "late", 0, 0, "late")},
		TimeoutMS: 2500,
	}}, receipt: OperationReceipt{ID: "batch-timeout", State: OperationAccepted}}
	if err := w.run(m); err != nil {
		t.Fatal(err)
	}
	if w.receipt.State != OperationFailed || w.receipt.Error != "operation timed out" {
		t.Fatalf("timeout was reset between commands: %+v", w.receipt)
	}
	if _, err := os.Stat(filepath.Join(workspace, "second-started")); err != nil {
		t.Fatalf("first command failed to complete within budget: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workspace, "late")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("later command ran: %v", err)
	}
}

func TestOperationBatchSubmissionIdempotency(t *testing.T) {
	t.Parallel()
	store, err := OpenOperations(OperationConfig{Workspace: t.TempDir(), StateDir: filepath.Join(t.TempDir(), "state")})
	if err != nil {
		t.Fatal(err)
	}
	req := OperationRequest{Commands: []Command{{Args: []string{"first"}}, {Args: []string{"second"}, Dir: "sub"}}, TimeoutMS: 1000, Input: []byte("input")}
	normalized, err := normalizeOperation(req)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := store.dir("batch")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	record := operationRecord{Request: normalized, Workspace: store.workspace, WorkspaceID: store.workspaceID, MachineID: store.machineID, Generation: store.generation}
	if err := writeJSON(filepath.Join(dir, "request.json"), record); err != nil {
		t.Fatal(err)
	}
	receipt := OperationReceipt{ID: "batch", State: OperationSucceeded, AcceptedAt: time.Now().UTC()}
	if err := writeJSON(filepath.Join(dir, "receipt.json"), receipt); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Submit(context.Background(), "batch", req); err != nil || !got.AcceptedAt.Equal(receipt.AcceptedAt) || got.State != OperationSucceeded {
		t.Fatalf("duplicate submission: %+v, %v", got, err)
	}
	for _, change := range []func(*OperationRequest){
		func(r *OperationRequest) { r.TimeoutMS++ },
		func(r *OperationRequest) { r.Commands[1].Args = []string{"changed"} },
		func(r *OperationRequest) { r.Commands[1].Dir = "." },
	} {
		changed := req
		changed.Commands = slices.Clone(req.Commands)
		change(&changed)
		if _, err := store.Submit(context.Background(), "batch", changed); !errors.Is(err, ErrOperationConflict) {
			t.Fatalf("changed batch reused operation ID: %v", err)
		}
	}
}
