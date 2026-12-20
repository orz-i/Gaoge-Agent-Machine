package machine

import (
	"context"
	"encoding/json"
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
	"unicode/utf8"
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
	if _, err = fmt.Fprintf(os.Stderr, "%s:stderr;", args[0]); err != nil {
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
		{"continue on error", func(r *operationRecord) { r.Request.ContinueOnError = true }, false},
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
	// These tests launch this test binary as a child process. Keep the worker
	// tests serialized so coverage mode does not race while writing covmeta.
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
			count := 3
			if tc.state == OperationFailed {
				count = 2
			}
			if len(receipt.Results) != count {
				t.Fatalf("executed command results: %+v", receipt.Results)
			}
			for i, result := range receipt.Results {
				if result.Index != i || result.StartedAt.IsZero() || result.FinishedAt.Before(result.StartedAt) {
					t.Fatalf("command %d timestamps/index: %+v", i, result)
				}
				if i == 1 && tc.bad {
					if result.State != OperationFailed || result.ExitCode != nil || result.Error == "" || result.Stdout != "" || result.Stderr != "" {
						t.Fatalf("spawn result: %+v", result)
					}
					continue
				}
				label := []string{"first", "second", "third"}[i]
				wantOut, wantCode, wantState := label+":;", 0, OperationSucceeded
				if i == 0 {
					wantOut = "first:input;"
				} else if i == 1 && tc.code != 0 {
					wantCode, wantState = tc.code, OperationFailed
				}
				if result.State != wantState || result.ExitCode == nil || *result.ExitCode != wantCode || result.Stdout != wantOut || result.Stderr != label+":stderr;" || result.Error != "" || result.Signal != "" || result.StdoutTruncated || result.StderrTruncated {
					t.Fatalf("command %d result: %+v", i, result)
				}
			}
			if _, err := os.Stat(filepath.Join(workspace, "sub", "first-done")); err != nil {
				t.Fatal(err)
			}
			if !receipt.StartedAt.Equal(receipt.Results[0].StartedAt) {
				t.Fatalf("receipt lost first command start: %+v", receipt)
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

func TestOperationContinueOnError(t *testing.T) {
	for _, tc := range []struct {
		name       string
		firstCode  int
		secondCode int
		bad        string
		spawnFirst bool
		wantCode   int
	}{
		{name: "all succeed"},
		{name: "middle nonzero exit", secondCode: 7, wantCode: 7},
		{name: "first nonzero exit wins", firstCode: 7, secondCode: 9, wantCode: 7},
		{name: "missing executable", bad: "executable", wantCode: 1},
		{name: "missing directory", bad: "directory", wantCode: 1},
		{name: "exit then spawn error", firstCode: 7, bad: "executable", wantCode: 7},
		{name: "spawn error then exit", secondCode: 9, spawnFirst: true, wantCode: 1},
		{name: "multiple spawn errors", bad: "directory", spawnFirst: true, wantCode: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, workspace := codingMachine(t, nil)
			first := batchStep(t, "first", tc.firstCode, 0, "")
			second := batchStep(t, "second", tc.secondCode, 0, "")
			if tc.spawnFirst {
				first = Command{Args: []string{filepath.Join(workspace, "first-missing")}}
			}
			switch tc.bad {
			case "executable":
				second = Command{Args: []string{filepath.Join(workspace, "second-missing")}}
			case "directory":
				second.Dir = "missing-directory"
			}
			dir := t.TempDir()
			w := operationWorker{dir: dir, record: operationRecord{Request: OperationRequest{
				Commands: []Command{first, second, batchStep(t, "third", 0, 0, "late")}, Input: []byte("input"), ContinueOnError: true,
			}}, receipt: OperationReceipt{ID: "continue", State: OperationAccepted}}
			if err := w.run(m); err != nil {
				t.Fatal(err)
			}
			var receipt OperationReceipt
			if err := readJSON(filepath.Join(dir, "receipt.json"), &receipt); err != nil {
				t.Fatal(err)
			}
			wantState := OperationSucceeded
			if tc.wantCode != 0 {
				wantState = OperationFailed
			}
			if receipt.State != wantState || receipt.ExitCode == nil || *receipt.ExitCode != tc.wantCode || len(receipt.Results) != 3 {
				t.Fatalf("overall receipt: %+v", receipt)
			}
			var combinedOut, combinedErr, firstErr string
			for i, result := range receipt.Results {
				if result.Index != i || result.StartedAt.IsZero() || result.FinishedAt.Before(result.StartedAt) || result.FinishedAt.After(receipt.FinishedAt) {
					t.Fatalf("command %d timestamps/index: %+v", i, result)
				}
				if i > 0 && result.StartedAt.Before(receipt.Results[i-1].FinishedAt) {
					t.Fatalf("commands overlapped: %+v", receipt.Results)
				}
				if i == 0 && tc.spawnFirst || i == 1 && tc.bad != "" {
					if result.State != OperationFailed || result.ExitCode != nil || result.Error == "" || result.Stdout != "" || result.Stderr != "" {
						t.Fatalf("command %d spawn result: %+v", i, result)
					}
					if firstErr == "" {
						firstErr = result.Error
					}
					continue
				}
				label := []string{"first", "second", "third"}[i]
				code := []int{tc.firstCode, tc.secondCode, 0}[i]
				state := OperationSucceeded
				if code != 0 {
					state = OperationFailed
				}
				out := label + ":;"
				if i == 0 {
					out = "first:input;"
				}
				if result.State != state || result.ExitCode == nil || *result.ExitCode != code || result.Stdout != out || result.Stderr != label+":stderr;" || result.Error != "" || result.Signal != "" || result.StdoutTruncated || result.StderrTruncated {
					t.Fatalf("command %d result: %+v", i, result)
				}
				combinedOut += out
				combinedErr += label + ":stderr;"
			}
			if receipt.Error != firstErr {
				t.Fatalf("overall error = %q, want first error %q", receipt.Error, firstErr)
			}
			for stream, want := range map[string]string{"stdout": combinedOut, "stderr": combinedErr} {
				data, err := os.ReadFile(filepath.Join(dir, stream))
				if err != nil || string(data) != want {
					t.Fatalf("durable %s = %q, %v; want %q", stream, data, err, want)
				}
				chunk, err := readOperationOutput(filepath.Join(dir, stream), 0, MaxOutputChunk, true)
				if err != nil || string(chunk.Data) != want || !chunk.Complete || chunk.NextOffset != int64(len(want)) {
					t.Fatalf("read %s = %+v, %v", stream, chunk, err)
				}
			}
			if _, err := os.Stat(filepath.Join(workspace, "late")); err != nil {
				t.Fatalf("remaining command did not run: %v", err)
			}
		})
	}
}

func TestOperationSingleCommandResults(t *testing.T) {
	for _, continueOnError := range []bool{false, true} {
		t.Run(fmt.Sprintf("continue=%t", continueOnError), func(t *testing.T) {
			m, _ := codingMachine(t, nil)
			dir := t.TempDir()
			w := operationWorker{dir: dir, record: operationRecord{Request: OperationRequest{Command: batchStep(t, "single", 0, 0, ""), ContinueOnError: continueOnError}}, receipt: OperationReceipt{ID: "single"}}
			if err := w.run(m); err != nil {
				t.Fatal(err)
			}
			var receipt map[string]json.RawMessage
			if err := readJSON(filepath.Join(dir, "receipt.json"), &receipt); err != nil {
				t.Fatal(err)
			}
			_, hasResults := receipt["results"]
			if hasResults != continueOnError {
				t.Fatalf("results present = %t, want %t", hasResults, continueOnError)
			}
			if continueOnError && (len(w.receipt.Results) != 1 || w.receipt.Results[0].State != OperationSucceeded || w.receipt.Results[0].Stdout != "single:;") {
				t.Fatalf("single command result: %+v", w.receipt.Results)
			}
		})
	}
}

func TestOperationBatchOutputHelper(t *testing.T) {
	index := slices.Index(os.Args, "--operation-batch-output")
	if index < 0 {
		return
	}
	data, err := os.ReadFile(os.Args[index+1])
	if err != nil {
		t.Fatal(err)
	}
	for _, stream := range []*os.File{os.Stdout, os.Stderr} {
		if _, err := stream.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	os.Exit(0)
}

func batchOutput(t testing.TB, path string) Command {
	t.Helper()
	worker, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return Command{Args: []string{worker, "-test.run=^TestOperationBatchOutputHelper$", "--", "--operation-batch-output", path}}
}

func TestOperationSingleCommandDurableOutput(t *testing.T) {
	output := strings.Repeat("x\xff", MaxOperationOutput/2+1)
	m, workspace := codingMachine(t, map[string]string{"output": output})
	req := OperationRequest{Commands: []Command{batchOutput(t, filepath.Join(workspace, "output"))}}
	w := operationWorker{dir: t.TempDir(), record: operationRecord{Request: req}, receipt: OperationReceipt{ID: "single"}}
	if err := w.run(m); err != nil {
		t.Fatal(err)
	}
	var r OperationReceipt
	if err := readJSON(filepath.Join(w.dir, "receipt.json"), &r); err != nil {
		t.Fatal(err)
	}
	if r.State != OperationSucceeded || r.StartedAt.IsZero() || len(r.Results) != 0 || !r.StdoutTruncated || !r.StderrTruncated {
		t.Fatalf("single command receipt: %+v", r)
	}
	for _, stream := range []string{"stdout", "stderr"} {
		data, err := os.ReadFile(filepath.Join(w.dir, stream))
		if err != nil || string(data) != output[:MaxOperationOutput] {
			t.Fatalf("durable %s changed: %d bytes, %v", stream, len(data), err)
		}
	}
}

func TestOperationCommandResultOutputBounds(t *testing.T) {
	for _, tc := range []struct {
		name, output, want string
		truncated          bool
	}{
		{"at limit", strings.Repeat("x", MaxCommandResultOutput), strings.Repeat("x", MaxCommandResultOutput), false},
		{"over limit", strings.Repeat("x", MaxCommandResultOutput+1024), strings.Repeat("x", MaxCommandResultOutput), true},
		{"multibyte boundary", strings.Repeat("界", MaxCommandResultOutput/3+1024), strings.Repeat("界", MaxCommandResultOutput/3), true},
		{"invalid UTF-8", "before\xffafter", "beforeafter", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, workspace := codingMachine(t, map[string]string{"output": tc.output})
			dir := t.TempDir()
			w := operationWorker{dir: dir, record: operationRecord{Request: OperationRequest{
				Commands: []Command{batchOutput(t, filepath.Join(workspace, "output")), batchStep(t, "after", 0, 0, "")}, ContinueOnError: true,
			}}, receipt: OperationReceipt{ID: "output"}}
			if err := w.run(m); err != nil {
				t.Fatal(err)
			}
			if w.receipt.State != OperationSucceeded || w.receipt.ExitCode == nil || *w.receipt.ExitCode != 0 || len(w.receipt.Results) != 2 || w.receipt.StdoutTruncated || w.receipt.StderrTruncated {
				t.Fatalf("overall output receipt: %+v", w.receipt)
			}
			result := w.receipt.Results[0]
			if result.Stdout != tc.want || result.Stderr != tc.want || len(result.Stdout) > MaxCommandResultOutput || len(result.Stderr) > MaxCommandResultOutput || !utf8.ValidString(result.Stdout) || !utf8.ValidString(result.Stderr) || result.StdoutTruncated != tc.truncated || result.StderrTruncated != tc.truncated {
				t.Fatalf("bounded result: stdout %d bytes, stderr %d bytes, flags %t/%t", len(result.Stdout), len(result.Stderr), result.StdoutTruncated, result.StderrTruncated)
			}
			if w.receipt.Results[1].Stdout != "after:;" || w.receipt.Results[1].Stderr != "after:stderr;" || w.receipt.Results[1].StdoutTruncated || w.receipt.Results[1].StderrTruncated {
				t.Fatalf("capture was not reset per command: %+v", w.receipt.Results[1])
			}
			for stream, suffix := range map[string]string{"stdout": "after:;", "stderr": "after:stderr;"} {
				data, err := os.ReadFile(filepath.Join(dir, stream))
				if err != nil || string(data) != tc.output+suffix {
					t.Fatalf("durable %s changed: %d bytes, %v", stream, len(data), err)
				}
				chunk, err := readOperationOutput(filepath.Join(dir, stream), 0, MaxOutputChunk, true)
				if err != nil || string(chunk.Data) != tc.output+suffix || !chunk.Complete {
					t.Fatalf("full %s output unavailable: %d bytes, %v", stream, len(chunk.Data), err)
				}
			}
		})
	}
}

func TestOperationTimeoutAndCancellation(t *testing.T) {
	for _, cancelViaFile := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel=%t", cancelViaFile), func(t *testing.T) {
			workspace, dir := t.TempDir(), t.TempDir()
			timeout := 1000
			if cancelViaFile {
				timeout = 600000
			}
			req := OperationRequest{Commands: []Command{batchStep(t, "waiting", 0, 30*time.Second, "ready"), batchStep(t, "late", 0, 0, "late")}, TimeoutMS: timeout, ContinueOnError: true}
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
			if len(w.receipt.Results) != 1 || w.receipt.Results[0].Index != 0 || w.receipt.Results[0].State != OperationCancelled || w.receipt.Results[0].ExitCode == nil || *w.receipt.Results[0].ExitCode != -1 || w.receipt.Results[0].StartedAt.IsZero() || w.receipt.Results[0].FinishedAt.Before(w.receipt.Results[0].StartedAt) {
				t.Fatalf("interrupted command result: %+v", w.receipt.Results)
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
	m, workspace := codingMachine(t, nil)
	w := operationWorker{dir: t.TempDir(), record: operationRecord{Request: OperationRequest{
		Commands:        []Command{batchStep(t, "first", 7, 1100*time.Millisecond, ""), batchStep(t, "second", 0, 1800*time.Millisecond, "second-started"), batchStep(t, "late", 0, 0, "late")},
		TimeoutMS:       2500,
		ContinueOnError: true,
	}}, receipt: OperationReceipt{ID: "batch-timeout", State: OperationAccepted}}
	if err := w.run(m); err != nil {
		t.Fatal(err)
	}
	if w.receipt.State != OperationFailed || w.receipt.Error != "operation timed out" {
		t.Fatalf("timeout was reset between commands: %+v", w.receipt)
	}
	if len(w.receipt.Results) != 2 || w.receipt.Results[0].State != OperationFailed || w.receipt.Results[1].State != OperationCancelled || w.receipt.ExitCode == nil || *w.receipt.ExitCode != -1 {
		t.Fatalf("timeout did not override earlier failure: %+v", w.receipt)
	}
	if _, err := os.Stat(filepath.Join(workspace, "second-started")); err != nil {
		t.Fatalf("first command failed to complete within budget: %v", err)
	}
	if _, err := os.Stat(filepath.Join(workspace, "late")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("later command ran: %v", err)
	}
}

func TestOperationContinueOnErrorCancel(t *testing.T) {
	worker, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	store, err := OpenOperations(OperationConfig{Workspace: t.TempDir(), StateDir: filepath.Join(t.TempDir(), "state"), WorkerPath: worker})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req := OperationRequest{Commands: []Command{
		batchStep(t, "failed", 7, 0, ""),
		batchStep(t, "waiting", 0, 30*time.Second, "ready"),
		batchStep(t, "late", 0, 0, "late"),
	}, ContinueOnError: true}
	if _, err := store.Submit(ctx, "cancel-batch", req); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if _, err := store.Cancel(cleanupCtx, "cancel-batch"); err != nil {
			t.Errorf("cancel test worker: %v", err)
		}
		for {
			lock, err := tryLockFile(workerLockFile(store.root, "cancel-batch"))
			if err == nil {
				closeOwnedTestResource(t, lock)
				break
			}
			if cleanupCtx.Err() != nil {
				t.Errorf("worker lock was not released: %v", err)
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
	waitReceipt(t, func() (OperationReceipt, error) { return store.Query("cancel-batch") }, func(r OperationReceipt) bool {
		_, err := os.Stat(filepath.Join(store.workspace, "ready"))
		return r.State == OperationRunning && err == nil
	})
	receipt, err := store.Cancel(ctx, "cancel-batch")
	if err != nil || receipt.State != OperationCancelled || receipt.ExitCode == nil || *receipt.ExitCode != -1 || len(receipt.Results) != 2 {
		t.Fatalf("Cancel: %+v, %v", receipt, err)
	}
	first, interrupted := receipt.Results[0], receipt.Results[1]
	if first.Index != 0 || first.State != OperationFailed || first.ExitCode == nil || *first.ExitCode != 7 || interrupted.Index != 1 || interrupted.State != OperationCancelled || interrupted.ExitCode == nil || *interrupted.ExitCode != -1 || interrupted.Signal != receipt.Signal {
		t.Fatalf("cancelled batch results: %+v", receipt.Results)
	}
	if _, err := os.Stat(filepath.Join(store.workspace, "late")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("later command ran after Cancel: %v", err)
	}
}

func seedCompletedOperation(t testing.TB, id string, req OperationRequest) (*Operations, string, OperationReceipt) {
	t.Helper()
	store, err := OpenOperations(OperationConfig{Workspace: t.TempDir(), StateDir: filepath.Join(t.TempDir(), "state")})
	if err != nil {
		t.Fatal(err)
	}
	normalized, err := normalizeOperation(req)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := store.dir(id)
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
	receipt := OperationReceipt{ID: id, MachineID: store.machineID, Generation: store.generation, State: OperationSucceeded, AcceptedAt: time.Now().UTC()}
	if err := writeJSON(filepath.Join(dir, "receipt.json"), receipt); err != nil {
		t.Fatal(err)
	}
	return store, dir, receipt
}

func TestOperationBatchSubmissionIdempotency(t *testing.T) {
	t.Parallel()
	req := OperationRequest{Commands: []Command{{Args: []string{"first"}}, {Args: []string{"second"}, Dir: "sub"}}, TimeoutMS: 1000, Input: []byte("input")}
	store, _, receipt := seedCompletedOperation(t, "batch", req)
	if got, err := store.Submit(context.Background(), "batch", req); err != nil || !got.AcceptedAt.Equal(receipt.AcceptedAt) || got.State != OperationSucceeded {
		t.Fatalf("duplicate submission: %+v, %v", got, err)
	}
	for _, change := range []func(*OperationRequest){
		func(r *OperationRequest) { r.Input = []byte("other") },
		func(r *OperationRequest) { r.TimeoutMS++ },
		func(r *OperationRequest) { r.ContinueOnError = true },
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

func TestOperationRevalidatesStoredRequest(t *testing.T) {
	t.Parallel()
	const id = "done"
	req := OperationRequest{Command: Command{Args: []string{"program"}}}
	store, dir, _ := seedCompletedOperation(t, id, req)
	if got, err := store.Submit(t.Context(), id, req); err != nil || got.State != OperationSucceeded {
		t.Fatalf("duplicate Submit: %+v, %v", got, err)
	}
	file := filepath.Join(dir, "request.json")
	if err := writeJSON(file, operationRecord{MachineID: "other"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Submit(t.Context(), id, req); !errors.Is(err, ErrOperationConflict) {
		t.Fatalf("Submit on different machine: %v", err)
	}
	if _, err := store.Query(id); !errors.Is(err, ErrOperationConflict) {
		t.Fatalf("Query on different machine: %v", err)
	}
	if _, err := store.ReadOutput(id, "stdout", 0, 1); !errors.Is(err, ErrOperationConflict) {
		t.Fatalf("ReadOutput on different machine: %v", err)
	}
	if err := os.WriteFile(file, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Submit(t.Context(), id, req); !errors.Is(err, ErrOperationUnknown) || got.State != OperationUnknown {
		t.Fatalf("Submit with corrupt request: %+v, %v", got, err)
	}
	if got, err := store.Query(id); err != nil || got.State != OperationUnknown {
		t.Fatalf("Query with corrupt request: %+v, %v", got, err)
	}
	if got, err := store.ReadOutput(id, "stdout", 0, 1); err != nil || got.Complete {
		t.Fatalf("ReadOutput with corrupt request: %+v, %v", got, err)
	}
}
