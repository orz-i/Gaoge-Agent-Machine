package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
	localmgmt "github.com/orz-i/Gaoge-Agent-Machine/client/local"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/connectstate"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

// Opt in with a freshly compiled root CLI, never a test-server substitute:
//
//	go build -mod=readonly -o workbench/bin/gam-acceptance.exe ./cmd/gam
//
// Then, from workbench/, set GAM_WORKBENCH_SERVER_BINARY to that absolute path and
// run go test -mod=readonly ./internal/app -run '^TestLocalServiceAcceptance$' -count=1 -v.
// This starts only a dedicated foreground process, not an installed OS service.
func TestLocalServiceAcceptance(t *testing.T) {
	binary := os.Getenv("GAM_WORKBENCH_SERVER_BINARY")
	if binary == "" {
		t.Skip("real local workbench acceptance: set GAM_WORKBENCH_SERVER_BINARY to a freshly compiled gam executable")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	service := startAcceptanceService(t, binary)
	profile, saved := service.discover(t, ctx)
	acceptanceManagement(t, ctx, profile, saved)
	acceptanceUnauthorized(t, ctx, profile.Info().Endpoint)
	firstAPI, first := acceptanceAPI(t, profile)
	firstController, firstUpdates := acceptanceController(t, ctx, profile)
	acceptanceFiles(t, ctx, first)

	command := acceptanceCommand()
	argv, err := json.Marshal(command.Args)
	if err != nil {
		t.Fatal(err)
	}
	var knownID string
	// Register cancellation before the sole submission, including ambiguous PUT
	// failures. Only failure cleanup may cancel this exact durable operation.
	t.Cleanup(func() {
		if knownID != "" {
			service.cancelFailedOperation(t, knownID)
		}
	})
	knownID, err = firstController.SubmitTask(acceptanceSnapshot(firstController).Target(), string(argv), command.Dir)
	if err != nil {
		t.Fatalf("submit original operation through the workbench controller: %v", err)
	}
	submitted := acceptanceWaitTask(t, ctx, firstController, firstUpdates, knownID, func(task Task) bool { return !task.Busy })
	if submitted.Error != "" || submitted.Unconfirmed {
		t.Fatalf("first controller rejected its submission receipt: error=%q details=%q receipt=%+v", submitted.Error, submitted.Details, submitted.Receipt)
	}
	original := submitted.Receipt
	if original.ID != knownID || original.Generation == "" || original.MachineID == "" || original.AcceptedAt.IsZero() {
		t.Fatalf("submission lost operation identity: %+v", original)
	}
	initialEvents, err := first.Events(ctx, "local", knownID, 0, 0)
	if err != nil {
		t.Fatalf("observe original operation: %v", err)
	}
	closeInitial := acceptanceEventCleanup(t, initialEvents)
	var consumed acceptanceOutput
	for !strings.Contains(consumed.stdout, "GAM_ACCEPTANCE_FIRST") {
		event := acceptanceNext(t, initialEvents, original)
		consumed.accept(t, event)
		if event.Receipt != nil && event.Receipt.Terminal() {
			t.Fatal("operation ended before the reconnect marker was released")
		}
	}
	if acceptanceLines(consumed.stdout) != "GAM_ACCEPTANCE_FIRST\n" || consumed.stderr != "" {
		t.Fatalf("unexpected output before window close: %+v", consumed)
	}
	closeInitial()
	closeAcceptanceController(t, firstController)
	firstAPI.Close() // Window close releases clients, never cancels the operation.

	fresh, rediscovered := service.discover(t, ctx)
	if rediscovered.InstanceID != saved.InstanceID || rediscovered.PID != saved.PID || !rediscovered.StartedAt.Equal(saved.StartedAt) {
		t.Fatal("client replacement unexpectedly replaced the service process")
	}
	acceptanceManagement(t, ctx, fresh, saved)
	secondAPI, second := acceptanceAPI(t, fresh)
	secondController, updates := acceptanceController(t, ctx, fresh)
	if len(acceptanceSnapshot(secondController).Tasks) != 0 {
		t.Fatal("fresh controller inherited a task index")
	}
	running, err := second.QueryOperation(ctx, "local", knownID)
	if err != nil {
		t.Fatalf("query original ID after window close: %v", err)
	}
	acceptanceIdentity(t, running, original)
	if running.State != v1.OperationRunning || running.ExitCode != nil {
		t.Fatalf("closing the first controller affected the gated operation: %+v", running)
	}
	for _, stream := range []string{"stdout", "stderr"} {
		chunk, readErr := second.ReadOutput(ctx, "local", knownID, stream, consumed.offset(stream), taskChunkSize)
		if readErr != nil {
			t.Fatalf("read saved %s cursor: %v", stream, readErr)
		}
		if len(chunk.Data) != 0 || chunk.NextOffset != consumed.offset(stream) || chunk.Complete {
			t.Fatalf("saved %s cursor replayed bytes or invented completion: %+v", stream, chunk)
		}
	}
	recoveryCtx, stopRecovery := context.WithTimeout(ctx, 20*time.Second)
	defer stopRecovery()
	recoveredEvents, err := second.Events(recoveryCtx, "local", knownID, consumed.stdoutOffset, consumed.stderrOffset)
	if err != nil {
		t.Fatalf("resume original operation at consumed cursors: %v", err)
	}
	closeRecovered := acceptanceEventCleanup(t, recoveredEvents)
	if n, uploadErr := second.Upload(ctx, "local", "acceptance-release", strings.NewReader("resume\n")); uploadErr != nil || n != 7 {
		t.Fatalf("release operation in its workspace: bytes=%d err=%v", n, uploadErr)
	}
	var completed v1.OperationReceipt
	for !completed.Terminal() {
		event := acceptanceNext(t, recoveredEvents, original)
		consumed.accept(t, event)
		if event.Receipt != nil {
			completed = *event.Receipt
		}
	}
	closeRecovered()
	acceptanceResult(t, completed, original)
	persisted, err := second.QueryOperation(ctx, "local", knownID)
	if err != nil {
		t.Fatalf("query persisted final receipt: %v", err)
	}
	acceptanceResult(t, persisted, original)
	if acceptanceLines(consumed.stdout) != "GAM_ACCEPTANCE_FIRST\nGAM_ACCEPTANCE_LAST\n" || acceptanceLines(consumed.stderr) != "GAM_ACCEPTANCE_STDERR\n" {
		t.Fatalf("recovered output was missing, duplicated or mixed: %+v", consumed)
	}
	for _, stream := range []string{"stdout", "stderr"} {
		chunk, readErr := second.ReadOutput(ctx, "local", knownID, stream, consumed.offset(stream), taskChunkSize)
		if readErr != nil {
			t.Fatalf("confirm completed %s output: %v", stream, readErr)
		}
		if !chunk.Complete || len(chunk.Data) != 0 || chunk.NextOffset != consumed.offset(stream) {
			t.Fatalf("completed %s cursor: %+v", stream, chunk)
		}
	}
	var counter bytes.Buffer
	if _, err := second.Download(ctx, "local", "acceptance-counter", &counter); err != nil {
		t.Fatalf("download operation side effect: %v", err)
	}
	if counter.String() != "once\n" {
		t.Fatalf("operation ran more than once: %q", counter.String())
	}

	// A new window has only the manually retained ID. Verify the real
	// controller's task recovery too; adapter success alone cannot establish it.
	target := acceptanceSnapshot(secondController).Target()
	if err := secondController.TrackTask(target, knownID); err != nil {
		t.Fatalf("track original ID in a fresh controller: %v", err)
	}
	tracked := acceptanceWaitTask(t, ctx, secondController, updates, knownID, func(task Task) bool { return !task.Busy })
	if tracked.Error != "" || tracked.Unconfirmed {
		t.Errorf("fresh controller rejected the real local receipt: error=%q details=%q receipt=%+v; formal receipt=%+v", tracked.Error, tracked.Details, tracked.Receipt, completed)
	} else {
		acceptanceResult(t, tracked.Receipt, original)
		if err := secondController.ManageTask(target.Profile, tracked.Key(), "output"); err != nil {
			t.Fatalf("recover tracked task output: %v", err)
		}
		tracked = acceptanceWaitTask(t, ctx, secondController, updates, knownID, func(task Task) bool { return !task.Streaming })
		if tracked.Error != "" || tracked.Stdout != consumed.stdout || tracked.Stderr != consumed.stderr || tracked.StdoutOffset != consumed.stdoutOffset || tracked.StderrOffset != consumed.stderrOffset {
			t.Errorf("controller did not recover the original output: %+v", tracked)
		}
		acceptanceResult(t, tracked.Receipt, original)
	}
	closeAcceptanceController(t, secondController)
	secondAPI.Close()
	service.stop(t)
	stopped, err := connectstate.LoadRuntime(service.stateDir)
	if err != nil {
		t.Fatalf("load final management metadata: %v", err)
	}
	if stopped.ProcessRunning || stopped.LocalAPI.Listening || stopped.TunnelState != v1.TunnelStopped || stopped.PID != saved.PID || stopped.InstanceID != saved.InstanceID || !stopped.StartedAt.Equal(saved.StartedAt) {
		t.Fatalf("shutdown did not retain stopped facts for this process: %+v", stopped)
	}
	if _, err := DiscoverLocalProfile(service.stateDir, "stopped acceptance"); err == nil {
		t.Error("discovery accepted the stopped service")
	}
	service.noTunnelCredentials(t)
}

type acceptanceService struct {
	cmd                 *exec.Cmd
	workspace, stateDir string
	done                chan struct{}
	waitErr             error // Read only after done closes.
}

func startAcceptanceService(t *testing.T, binary string, extra ...string) *acceptanceService {
	t.Helper()
	absolute, err := filepath.Abs(binary)
	if err != nil {
		t.Fatal(err)
	}
	s := &acceptanceService{workspace: t.TempDir(), stateDir: filepath.Join(t.TempDir(), "private-state"), done: make(chan struct{})}
	if err := platform.MkdirAllPrivate(s.stateDir); err != nil {
		t.Fatal(err)
	}
	if err := platform.CheckPrivateDir(s.stateDir); err != nil {
		t.Fatal(err)
	}
	s.noTunnelCredentials(t)
	log, err := os.Create(filepath.Join(s.workspace, "acceptance-service.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := log.Close(); err != nil {
			t.Errorf("close dedicated service log: %v", err)
		}
	})
	args := []string{"connect", "--local-only", "--workspace", s.workspace, "--state-dir", s.stateDir, "--local-listen", "127.0.0.1:0"}
	s.cmd = exec.Command(absolute, append(args, extra...)...)
	s.cmd.Dir, s.cmd.Stdout, s.cmd.Stderr = s.workspace, log, log
	if err := s.cmd.Start(); err != nil {
		t.Fatalf("start compiled gam connect --local-only: %v", err)
	}
	go func() {
		s.waitErr = s.cmd.Wait()
		close(s.done)
	}()
	t.Cleanup(func() { s.cleanup(t) })
	return s
}

func (s *acceptanceService) discover(t *testing.T, parent context.Context) (Profile, v1.ConnectStatus) {
	t.Helper()
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	var lastErr error
	for {
		saved, err := connectstate.LoadRuntime(s.stateDir)
		lastErr = err
		if err == nil && saved.ProcessRunning && saved.LocalAPI.Listening {
			profile, discoveryErr := DiscoverLocalProfile(s.stateDir, "真实本机验收")
			lastErr = discoveryErr
			if discoveryErr == nil {
				if saved.PID != s.cmd.Process.Pid || saved.TunnelState != v1.TunnelStopped {
					t.Fatalf("discovery belongs to another process or started a tunnel: %+v", saved)
				}
				s.noTunnelCredentials(t)
				return profile, saved
			}
		}
		select {
		case <-s.done:
			t.Fatalf("dedicated gam exited before discovery: %v", s.waitErr)
		case <-ctx.Done():
			t.Fatalf("discover dedicated gam: %v (last error: %v)", ctx.Err(), lastErr)
		case <-tick.C:
		}
	}
}

func (s *acceptanceService) noTunnelCredentials(t *testing.T) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(s.stateDir, "tunnel-credentials.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("local-only acceptance must not create or consume tunnel credentials: %v", err)
	}
}

func (s *acceptanceService) stop(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	if err := localmgmt.RequestShutdown(ctx, s.stateDir); err != nil {
		t.Fatalf("request shutdown of dedicated gam: %v", err)
	}
	select {
	case <-s.done:
		if s.waitErr != nil {
			t.Fatalf("reap dedicated gam after shutdown: %v", s.waitErr)
		}
	case <-ctx.Done():
		t.Fatal("dedicated gam did not exit after authenticated shutdown")
	}
}

func (s *acceptanceService) cleanup(t *testing.T) {
	t.Helper()
	select {
	case <-s.done:
		if s.waitErr != nil {
			t.Errorf("dedicated gam process result: %v", s.waitErr)
		}
		return
	default:
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	if err := localmgmt.RequestShutdown(ctx, s.stateDir); err != nil {
		t.Errorf("cleanup shutdown of dedicated gam: %v", err)
	}
	select {
	case <-s.done:
		if s.waitErr != nil {
			t.Errorf("reap dedicated gam during cleanup: %v", s.waitErr)
		}
		return
	case <-ctx.Done():
		t.Errorf("dedicated gam PID %d did not exit; killing only its owned process handle", s.cmd.Process.Pid)
	}
	if err := s.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("kill dedicated gam process: %v", err)
	}
	reap, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	select {
	case <-s.done:
		var exitErr *exec.ExitError
		if s.waitErr != nil && !errors.As(s.waitErr, &exitErr) {
			t.Errorf("reap killed gam process: %v", s.waitErr)
		}
	case <-reap.Done():
		t.Error("could not reap the dedicated gam process")
	}
}

func (s *acceptanceService) cancelFailedOperation(t *testing.T, id string) {
	t.Helper()
	if !t.Failed() {
		return
	}
	// The matching CLI can cancel this reservation even if HTTP failed.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.cmd.Path, "operation", "cancel", "--workspace", s.workspace, "--state-dir", s.stateDir, "--id", id)
	data, err := cmd.Output()
	if err != nil {
		// Workbench-generated IDs are lowercase and name their store directory directly.
		if _, statErr := os.Stat(filepath.Join(s.stateDir, id)); errors.Is(statErr, os.ErrNotExist) {
			return // The sole submission failed before publication.
		}
		t.Errorf("cancel dedicated operation after failure: %v", err)
		return
	}
	var receipt v1.OperationReceipt
	if err := json.Unmarshal(data, &receipt); err != nil || receipt.ID != id || !receipt.Terminal() {
		t.Errorf("unexpected cancellation receipt: id=%q state=%s err=%v", receipt.ID, receipt.State, err)
	}
}

func acceptanceManagement(t *testing.T, ctx context.Context, profile Profile, saved v1.ConnectStatus) {
	t.Helper()
	c, err := client.New(profile.Info().Endpoint, profile.token)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	live, err := c.ManagementStatus(ctx)
	if err != nil {
		t.Fatalf("authenticated formal management endpoint: %v", err)
	}
	if err := client.ValidateManagementStatus(live); err != nil {
		t.Fatal(err)
	}
	if !live.ProcessRunning || !live.LocalAPI.Listening || live.TunnelState != v1.TunnelStopped || live.InstanceID != saved.InstanceID || live.PID != saved.PID || !live.StartedAt.Equal(saved.StartedAt) || live.LocalAPI.Address != saved.LocalAPI.Address {
		t.Fatalf("formal endpoint disagrees with private discovery: %+v", live)
	}
}

func acceptanceUnauthorized(t *testing.T, ctx context.Context, endpoint string) {
	t.Helper()
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	c := &http.Client{Transport: transport, Timeout: 3 * time.Second}
	for _, path := range []string{"/v1/management/status", "/v1/machines", "/v1/machines/local/files?path=."} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatalf("unauthenticated HTTP request: %v", err)
		}
		if err := resp.Body.Close(); err != nil {
			t.Errorf("close unauthenticated response: %v", err)
		}
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("unauthenticated %s returned %d, want 401", path, resp.StatusCode)
		}
	}
}

func acceptanceAPI(t *testing.T, profile Profile) (API, WorkflowAPI) {
	t.Helper()
	api, err := NewGAM(profile)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(api.Close)
	provider, ok := api.(workflowProvider)
	if !ok {
		t.Fatal("real GAM adapter does not expose WorkflowAPI")
	}
	return api, provider.Workflows()
}

func acceptanceController(t *testing.T, ctx context.Context, profile Profile) (*Controller, <-chan struct{}) {
	t.Helper()
	c, updates := connectedController(t, ctx, profile)
	s := acceptanceSnapshot(c)
	if s.Status.Service != Running || s.Status.LocalAPI != Connected || s.Status.Tunnel != Stopped || s.Status.LastError != "" || s.MachineError != "" || len(s.Machines) != 1 || s.Machines[0].ID != "local" || s.Machines[0].Backend != "local" || s.Machines[0].State != "running" {
		t.Fatalf("real workbench adapter did not list the local-only machine: %+v", s)
	}
	c.SelectMachine("local")
	return c, updates
}

func connectedController(t *testing.T, ctx context.Context, profile Profile) (*Controller, <-chan struct{}) {
	t.Helper()
	updates := make(chan struct{}, 1)
	c := NewController(ctx, func(Snapshot) {
		select {
		case updates <- struct{}{}:
		default:
		}
	})
	t.Cleanup(func() { closeAcceptanceController(t, c) })
	if err := c.Connect(profile); err != nil {
		t.Fatal(err)
	}
	acceptanceWaitSnapshot(t, ctx, c, updates, func(s Snapshot) bool { return !s.MachinesAt.IsZero() })
	return c, updates
}

func acceptanceSnapshot(c *Controller) Snapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.snapshotLocked()
}

func acceptanceWaitSnapshot(t *testing.T, parent context.Context, c *Controller, updates <-chan struct{}, match func(Snapshot) bool) Snapshot {
	t.Helper()
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	for {
		s := acceptanceSnapshot(c)
		if match(s) {
			return s
		}
		select {
		case <-updates:
		case <-ctx.Done():
			t.Fatalf("workbench controller did not publish the expected result: %v (revision %d)", ctx.Err(), s.Revision)
		}
	}
}

func closeAcceptanceController(t *testing.T, c *Controller) {
	t.Helper()
	c.mu.Lock()
	sess := c.session
	c.mu.Unlock()
	c.Close()
	c.WaitDesktop()
	if sess == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	select {
	case <-sess.done: // Includes closing the controller's real GAM API client.
	case <-ctx.Done():
		t.Error("workbench controller did not release its polling client")
	}
}

func acceptanceWaitTask(t *testing.T, ctx context.Context, c *Controller, updates <-chan struct{}, id string, match func(Task) bool) Task {
	t.Helper()
	var result Task
	acceptanceWaitSnapshot(t, ctx, c, updates, func(s Snapshot) bool {
		for _, task := range s.Tasks {
			if task.ID == id && match(task) {
				result = task
				return true
			}
		}
		return false
	})
	return result
}

func acceptanceFiles(t *testing.T, ctx context.Context, api WorkflowAPI) {
	t.Helper()
	const (
		dir      = "验收 空间/子目录"
		name     = dir + "/文 #%.txt"
		original = "你好 GAM\nneedle before\n"
		patched  = "你好 GAM\nneedle after\n"
	)
	if err := api.MkdirAll(ctx, "local", dir); err != nil {
		t.Fatal(err)
	}
	if n, err := api.Upload(ctx, "local", name, strings.NewReader(original)); err != nil || n != int64(len(original)) {
		t.Fatalf("Unicode upload: bytes=%d err=%v", n, err)
	}
	var downloaded bytes.Buffer
	if n, err := api.Download(ctx, "local", name, &downloaded); err != nil || n != int64(len(original)) || downloaded.String() != original {
		t.Fatalf("Unicode download: bytes=%d body=%q err=%v", n, downloaded.String(), err)
	}
	search, err := api.SearchFiles(ctx, "local", v1.SearchFilesRequest{Path: dir, Query: "needle", Glob: "*.txt", MaxResults: 10})
	if err != nil || search.Truncated || len(search.Matches) != 1 || search.Matches[0].Path != name || search.Matches[0].Line != 2 || search.Matches[0].Text != "needle before" {
		t.Fatalf("Unicode search: %+v err=%v", search, err)
	}
	patch, err := api.PatchFile(ctx, "local", v1.PatchFileRequest{Path: name, OldText: "needle before", NewText: "needle after"})
	if err != nil || patch.Path != name || patch.Replacements != 1 || patch.Bytes != int64(len(patched)) {
		t.Fatalf("Unicode patch: %+v err=%v", patch, err)
	}
	downloaded.Reset()
	if _, err := api.Download(ctx, "local", name, &downloaded); err != nil || downloaded.String() != patched {
		t.Fatalf("download patched file: body=%q err=%v", downloaded.String(), err)
	}
	entries, err := api.List(ctx, "local", dir)
	if err != nil || len(entries) != 1 || entries[0].Name != "文 #%.txt" || entries[0].Directory || entries[0].Size != int64(len(patched)) {
		t.Fatalf("Unicode directory listing: %+v err=%v", entries, err)
	}
}

func acceptanceCommand() v1.Command {
	if runtime.GOOS == "windows" {
		return v1.Command{Dir: ".", Args: []string{"powershell.exe", "-NoLogo", "-NoProfile", "-NonInteractive", "-Command", `
$ErrorActionPreference = 'Stop'
$root = (Get-Location).Path
[IO.File]::AppendAllText((Join-Path $root 'acceptance-counter'), ('once' + [char]10))
[Console]::Out.WriteLine('GAM_ACCEPTANCE_FIRST')
$deadline = [DateTime]::UtcNow.AddSeconds(8)
while (-not [IO.File]::Exists((Join-Path $root 'acceptance-release'))) {
    if ([DateTime]::UtcNow -ge $deadline) { exit 98 }
    Start-Sleep -Milliseconds 25
}
[Console]::Out.WriteLine('GAM_ACCEPTANCE_LAST')
[Console]::Error.WriteLine('GAM_ACCEPTANCE_STDERR')
exit 23
`}}
	}
	return v1.Command{Dir: ".", Args: []string{"/bin/sh", "-c", `
set -eu
printf 'once\n' >> acceptance-counter
printf 'GAM_ACCEPTANCE_FIRST\n'
i=0
while [ ! -f acceptance-release ]; do
    i=$((i + 1))
    [ "$i" -lt 320 ] || exit 98
    sleep 0.025
done
printf 'GAM_ACCEPTANCE_LAST\n'
printf 'GAM_ACCEPTANCE_STDERR\n' >&2
exit 23
`}}
}

type acceptanceOutput struct {
	stdout, stderr             string
	stdoutOffset, stderrOffset int64
}

func (o *acceptanceOutput) offset(stream string) int64 {
	if stream == "stderr" {
		return o.stderrOffset
	}
	return o.stdoutOffset
}

func (o *acceptanceOutput) accept(t *testing.T, event v1.OutputEvent) {
	t.Helper()
	if event.Chunk == nil {
		return
	}
	text, offset := &o.stdout, &o.stdoutOffset
	if event.Stream == "stderr" {
		text, offset = &o.stderr, &o.stderrOffset
	} else if event.Stream != "stdout" {
		t.Fatalf("unknown output stream %q", event.Stream)
	}
	if event.Chunk.NextOffset != *offset+int64(len(event.Chunk.Data)) {
		t.Fatal("SSE skipped or replayed bytes after the consumed cursor")
	}
	*text += string(event.Chunk.Data)
	*offset = event.Chunk.NextOffset
}

func acceptanceNext(t *testing.T, events OperationEvents, original v1.OperationReceipt) v1.OutputEvent {
	t.Helper()
	event, err := events.Next()
	if err != nil {
		t.Fatalf("read actual operation events: %v", err)
	}
	if event.Error != nil {
		t.Fatalf("operation events reported an error: %+v", event.Error)
	}
	if event.Receipt != nil {
		acceptanceIdentity(t, *event.Receipt, original)
	}
	return event
}

func acceptanceEventCleanup(t *testing.T, events OperationEvents) func() {
	t.Helper()
	closeEvents := sync.OnceFunc(func() {
		if err := events.Close(); err != nil {
			t.Errorf("close actual operation events: %v", err)
		}
	})
	t.Cleanup(closeEvents)
	return closeEvents
}

func acceptanceIdentity(t *testing.T, receipt, original v1.OperationReceipt) {
	t.Helper()
	if receipt.ID != original.ID || receipt.Generation != original.Generation || receipt.MachineID != original.MachineID || !receipt.AcceptedAt.Equal(original.AcceptedAt) {
		t.Fatalf("original operation identity changed: got=%+v original=%+v", receipt, original)
	}
}

func acceptanceResult(t *testing.T, receipt, original v1.OperationReceipt) {
	t.Helper()
	acceptanceIdentity(t, receipt, original)
	if receipt.State != v1.OperationFailed || receipt.ExitCode == nil || *receipt.ExitCode != 23 || receipt.StartedAt.IsZero() || receipt.FinishedAt.Before(receipt.StartedAt) || receipt.Error != "" || receipt.Signal != "" || receipt.StdoutTruncated || receipt.StderrTruncated {
		t.Fatalf("original operation lost its observed nonzero exit: %+v", receipt)
	}
}

func acceptanceLines(text string) string { return strings.ReplaceAll(text, "\r\n", "\n") }
