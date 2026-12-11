package machine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// GAM-17: Windows ports of operation_test.go, plus detached worker checks.

// Helper modes run in a child copy of the test binary. The submitter mode
// submits one operation and exits at once, like a CLI or a service that
// stops after accepting; the query mode reads a receipt from a fresh process.
const (
	testOpModeEnv           = "GAM_TEST_OPERATION_MODE"
	testOpStateEnv          = "GAM_TEST_OPERATION_STATE"
	testOpWSEnv             = "GAM_TEST_OPERATION_WORKSPACE"
	testOpIDEnv             = "GAM_TEST_OPERATION_ID"
	testOpRequestEnv        = "GAM_TEST_OPERATION_REQUEST"
	testWorkerDelayTokenEnv = "GAM_TEST_OPERATION_DELAY_TOKEN"
	testWorkerStartedEnv    = "GAM_TEST_OPERATION_DELAY_STARTED"
	testWorkerReleaseEnv    = "GAM_TEST_OPERATION_DELAY_RELEASE"
	testWorkerDoneEnv       = "GAM_TEST_OPERATION_DELAY_DONE"
)

func closeOperationTestHandle(t *testing.T, handle windows.Handle) {
	t.Helper()
	if err := windows.CloseHandle(handle); err != nil {
		t.Errorf("close test handle: %v", err)
	}
}

func stopOperationTestProcess(t *testing.T, cmd *exec.Cmd) {
	t.Helper()
	if cmd.ProcessState != nil {
		return
	}
	if err := cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("kill test process: %v", err)
	}
	var exitErr *exec.ExitError
	if err := cmd.Wait(); err != nil && !errors.As(err, &exitErr) {
		t.Errorf("reap terminated test process: %v", err)
	}
}

func writeOperationTestRelease(t *testing.T, file string) {
	t.Helper()
	if err := os.WriteFile(file, []byte("release"), 0o600); err != nil {
		t.Errorf("release test worker: %v", err)
	}
}

func TestMain(m *testing.M) {
	// Exercise the real detached worker path without building a second CLI.
	if len(os.Args) == 6 && os.Args[1] == "operation-worker" && os.Args[2] == "--state-dir" && os.Args[4] == "--id" {
		workerToken := os.Getenv(OperationWorkerTokenEnv)
		done := os.Getenv(testWorkerDoneEnv)
		lock, err := InheritedWorkerLock()
		if err == nil {
			err = runOperationWorker(os.Args[3], os.Args[5], lock, delayedWorkerTestHook(workerToken))
		}
		if done != "" {
			message := "ok"
			if err != nil {
				message = err.Error()
			}
			err = errors.Join(err, os.WriteFile(done, []byte(message), 0o600))
		}
		if err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	if executable := os.Getenv(testBrowserHelperEnv); executable != "" {
		fmt.Fprintln(os.Stderr, runBrowserHelper(executable))
		os.Exit(1)
	}
	if mode := os.Getenv(testOpModeEnv); mode != "" {
		if err := runOperationHelper(mode); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// delayedWorkerTestHook pauses after validating the reservation token but
// before lock adoption. This makes the reservation-replacement race
// deterministic while retaining a real worker process and Windows locks.
func delayedWorkerTestHook(workerToken string) func() error {
	return func() error {
		delayToken := os.Getenv(testWorkerDelayTokenEnv)
		started, release := os.Getenv(testWorkerStartedEnv), os.Getenv(testWorkerReleaseEnv)
		if err := errors.Join(os.Unsetenv(testWorkerDelayTokenEnv), os.Unsetenv(testWorkerStartedEnv),
			os.Unsetenv(testWorkerReleaseEnv), os.Unsetenv(testWorkerDoneEnv)); err != nil {
			return err
		}
		if delayToken != "*" && (delayToken == "" || delayToken != workerToken) {
			return nil
		}
		if started == "" || release == "" {
			return errors.New("incomplete delayed-worker test gate")
		}
		if err := os.WriteFile(started, []byte("started"), 0o600); err != nil {
			return err
		}
		deadline := time.Now().Add(30 * time.Second)
		for {
			if _, err := os.Stat(release); err == nil {
				return nil
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
			if time.Now().After(deadline) {
				return errors.New("delayed-worker test gate timed out")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func runOperationHelper(mode string) error {
	worker, err := os.Executable()
	if err != nil {
		return err
	}
	store, err := OpenOperations(OperationConfig{Workspace: os.Getenv(testOpWSEnv), StateDir: os.Getenv(testOpStateEnv), WorkerPath: worker})
	if err != nil {
		return err
	}
	id := os.Getenv(testOpIDEnv)
	var r OperationReceipt
	switch mode {
	case "submit":
		var req OperationRequest
		if err = json.Unmarshal([]byte(os.Getenv(testOpRequestEnv)), &req); err != nil {
			return err
		}
		r, err = store.Submit(context.Background(), id, req)
	case "query":
		r, err = store.Query(id)
	default:
		return errors.New("unknown helper mode")
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(r)
}

// operationHelper prepares a helper child for the store at state/ws.
func operationHelper(t *testing.T, mode, state, ws, id string, req *OperationRequest) *exec.Cmd {
	t.Helper()
	env := append(os.Environ(), testOpModeEnv+"="+mode, testOpStateEnv+"="+state, testOpWSEnv+"="+ws, testOpIDEnv+"="+id)
	if req != nil {
		data, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		env = append(env, testOpRequestEnv+"="+string(data))
	}
	cmd := exec.Command(os.Args[0])
	cmd.Env = env
	return cmd
}

func helperReceipt(t *testing.T, out []byte, err error) OperationReceipt {
	t.Helper()
	if err != nil {
		t.Fatalf("helper: %v %s", err, out)
	}
	var r OperationReceipt
	if err = json.Unmarshal(out, &r); err != nil {
		t.Fatalf("helper output %q: %v", out, err)
	}
	return r
}

func openTestOperations(t *testing.T) (store *Operations, cfg OperationConfig) {
	t.Helper()
	worker, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cfg = OperationConfig{Workspace: t.TempDir(), StateDir: filepath.Join(t.TempDir(), "state"), WorkerPath: worker}
	store, err = OpenOperations(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return store, cfg
}

// waitWorkerReleased waits until no worker holds the operation's lock, so
// that the temporary directories can be removed.
func waitWorkerReleased(t *testing.T, store *Operations, id string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		f, err := tryLockFile(workerLockFile(store.root, id))
		if err == nil {
			closeOwnedTestResource(t, f)
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("worker lock still held: %v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestWindowsLocalOperations(t *testing.T) {
	store, cfg := openTestOperations(t)
	ws := store.workspace
	script := "Add-Content -NoNewline -Path count -Value x; [Console]::Out.Write([Console]::In.ReadToEnd()); [Console]::Error.Write('error'); exit 7"
	req := OperationRequest{Command: Command{Args: powershell(script)}, Input: []byte("hello world")}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); _, e := store.Submit(ctx, "once", req); errs <- e }()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	// A completely new SDK binding queries the same physical execution.
	store, err := OpenOperations(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r := waitReceipt(t, func() (OperationReceipt, error) { return store.Query("once") }, OperationReceipt.Terminal)
	if r.State != OperationFailed || r.ExitCode == nil || *r.ExitCode != 7 {
		t.Fatalf("receipt: %+v", r)
	}
	waitWorkerReleased(t, store, "once")
	count, err := os.ReadFile(filepath.Join(ws, "count"))
	if err != nil || string(count) != "x" {
		t.Fatalf("duplicate execution: %q %v", count, err)
	}
	if again, err := store.Submit(ctx, "once", req); err != nil || again.State != r.State || !again.AcceptedAt.Equal(r.AcceptedAt) {
		t.Fatalf("duplicate: %+v %v", again, err)
	}
	if _, err = store.Submit(ctx, "once", OperationRequest{Command: Command{Args: []string{"cmd.exe", "/c", "exit 0"}}}); !errors.Is(err, ErrOperationConflict) {
		t.Fatalf("conflict: %v", err)
	}
	first, err := store.ReadOutput("once", "stdout", 0, 5)
	if err != nil || string(first.Data) != "hello" || first.NextOffset != 5 || first.Complete {
		t.Fatalf("first: %+v %v", first, err)
	}
	last, err := store.ReadOutput("once", "stdout", first.NextOffset, 16)
	if err != nil || string(last.Data) != " world" || !last.Complete {
		t.Fatalf("last: %+v %v", last, err)
	}
	stderr, err := store.ReadOutput("once", "stderr", 0, 16)
	if err != nil || string(stderr.Data) != "error" || !stderr.Complete {
		t.Fatalf("stderr: %+v %v", stderr, err)
	}
	if _, err = store.ReadOutput("once", "stdout", 100, 16); err == nil {
		t.Fatal("offset beyond output accepted")
	}
}

// Cancel terminates the workload's whole Job Object, including descendants,
// and records Cancelled with ExitCode -1.
func TestWindowsOperationCancel(t *testing.T) {
	store, _ := openTestOperations(t)
	ws := store.workspace
	script := "$p = Start-Process -PassThru -NoNewWindow -RedirectStandardOutput ping.out -FilePath ping.exe -ArgumentList '-n','60','127.0.0.1'; " +
		"Set-Content -Path pid.tmp -Value $p.Id; Move-Item pid.tmp pid; [Console]::Out.Write('ready'); Wait-Process -Id $p.Id; Set-Content -Path late -Value bad"
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, err := store.Submit(ctx, "cancel", OperationRequest{Command: Command{Args: powershell(script)}}); err != nil {
		t.Fatal(err)
	}
	waitReceipt(t, func() (OperationReceipt, error) {
		r, err := store.Query("cancel")
		if err != nil {
			return r, err
		}
		chunk, err := store.ReadOutput("cancel", "stdout", 0, 16)
		if err == nil && string(chunk.Data) == "ready" {
			return r, nil
		}
		r.State = OperationAccepted
		return r, err
	}, func(r OperationReceipt) bool { return r.State == OperationRunning })
	pid := waitPIDFile(t, filepath.Join(ws, "pid"), make(chan struct{}))
	grandchild, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
	if err != nil {
		t.Fatalf("open grandchild %d: %v", pid, err)
	}
	defer closeOperationTestHandle(t, grandchild)
	r, err := store.Cancel(ctx, "cancel")
	if err != nil || r.State != OperationCancelled || r.ExitCode == nil || *r.ExitCode != -1 || r.Signal != "" {
		t.Fatalf("cancel: %+v %v", r, err)
	}
	if event, err := windows.WaitForSingleObject(grandchild, 5000); err != nil || event != windows.WAIT_OBJECT_0 {
		t.Fatalf("grandchild %d still running: event=%d err=%v", pid, event, err)
	}
	waitWorkerReleased(t, store, "cancel")
	if _, err = os.Stat(filepath.Join(ws, "late")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("cancelled command reached late step: %v", err)
	}
	if again, err := store.Cancel(ctx, "cancel"); err != nil || again.State != OperationCancelled {
		t.Fatalf("repeated cancel: %+v %v", again, err)
	}
}

func TestWindowsOperationUnknownDoesNotReplay(t *testing.T) {
	store, cfg := openTestOperations(t)
	req := OperationRequest{Command: Command{Args: []string{"cmd.exe", "/c", "echo bad> replayed"}, Dir: "."}}
	dir := filepath.Join(store.root, "lost")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	record := operationRecord{Request: req, Workspace: store.workspace, WorkspaceID: store.workspaceID, MachineID: store.machineID, Generation: store.generation}
	if err := writeJSON(filepath.Join(dir, "request.json"), record); err != nil {
		t.Fatal(err)
	}
	if err := writeJSON(filepath.Join(dir, "receipt.json"), OperationReceipt{ID: "lost", MachineID: store.machineID, Generation: store.generation, State: OperationRunning}); err != nil {
		t.Fatal(err)
	}
	r, err := store.Submit(context.Background(), "lost", req)
	if err != nil || r.State != OperationUnknown {
		t.Fatalf("lost: %+v %v", r, err)
	}
	if _, err = os.Stat(filepath.Join(store.workspace, "replayed")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unknown was replayed: %v", err)
	}
	if _, err = store.Query("../lost"); err == nil {
		t.Fatal("path escape accepted")
	}
	if _, err = store.Query("lost.lock"); err == nil {
		t.Fatal("lock file name accepted as an operation ID")
	}
	cfg.StateDir = filepath.Join(cfg.Workspace, "state")
	if _, err = OpenOperations(cfg); err == nil {
		t.Fatal("state inside workspace accepted")
	}
}

func TestWindowsIncompletePrivateReservationDoesNotStrandID(t *testing.T) {
	store, _ := openTestOperations(t)
	stage, err := os.MkdirTemp(store.root, ".reservation-")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(stage, "request.json"), []byte("incomplete"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A leftover, unheld lock file from a failed attempt does not matter.
	if err = os.WriteFile(workerLockFile(store.root, "retry"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// A crash before atomic publication has no public operation identity.
	if _, err = store.Query("retry"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staged reservation exposed: %v", err)
	}
	req := OperationRequest{Command: Command{Args: powershell("Add-Content -NoNewline -Path count -Value x")}}
	if _, err = store.Submit(context.Background(), "retry", req); err != nil {
		t.Fatal(err)
	}
	r := waitReceipt(t, func() (OperationReceipt, error) { return store.Query("retry") }, OperationReceipt.Terminal)
	if r.State != OperationSucceeded {
		t.Fatalf("receipt: %+v", r)
	}
	waitWorkerReleased(t, store, "retry")
	if _, err = store.Submit(context.Background(), "retry", req); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(store.workspace, "count"))
	if err != nil || string(data) != "x" {
		t.Fatalf("duplicate: %q %v", data, err)
	}
}

// parentProcess returns the parent PID and image name of pid.
func parentProcess(t *testing.T, pid uint32) (uint32, string) {
	t.Helper()
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer closeOperationTestHandle(t, snapshot)
	entry := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if entry.ProcessID == pid {
			parent := entry.ParentProcessID
			for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
				if entry.ProcessID == parent {
					return parent, windows.UTF16ToString(entry.ExeFile[:])
				}
			}
			t.Fatalf("parent %d of %d not found", parent, pid)
		}
	}
	t.Fatalf("process %d not found: %v", pid, err)
	return 0, ""
}

// A worker that dies without a terminal receipt leaves an unknown outcome:
// closing its handle to the workload's job ends the workload, and neither a
// new store, a new process nor a repeated Submit runs it again.
func TestWindowsInterruptedWorkerIsUnknown(t *testing.T) {
	store, cfg := openTestOperations(t)
	ws := store.workspace
	script := "Add-Content -NoNewline -Path count -Value x; Set-Content -Path pid.tmp -Value $PID; Move-Item pid.tmp pid; Start-Sleep 60; Set-Content -Path late -Value bad"
	req := OperationRequest{Command: Command{Args: powershell(script)}}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, err := store.Submit(ctx, "interrupted", req); err != nil {
		t.Fatal(err)
	}
	pid := waitPIDFile(t, filepath.Join(ws, "pid"), make(chan struct{}))
	workload, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
	if err != nil {
		t.Fatalf("open workload %d: %v", pid, err)
	}
	defer closeOperationTestHandle(t, workload)
	wpid, image := parentProcess(t, pid)
	if !strings.EqualFold(image, filepath.Base(os.Args[0])) {
		t.Fatalf("workload parent %d is %q, not the worker", wpid, image)
	}
	if r, err := store.Query("interrupted"); err != nil || r.State != OperationRunning {
		t.Fatalf("running: %+v %v", r, err)
	}
	worker, err := windows.OpenProcess(windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, wpid)
	if err != nil {
		t.Fatalf("open worker %d: %v", wpid, err)
	}
	defer closeOperationTestHandle(t, worker)
	if err = windows.TerminateProcess(worker, 1); err != nil {
		t.Fatal(err)
	}
	if event, err := windows.WaitForSingleObject(workload, 5000); err != nil || event != windows.WAIT_OBJECT_0 {
		t.Fatalf("workload %d survived its worker: event=%d err=%v", pid, event, err)
	}
	store, err = OpenOperations(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r := waitReceipt(t, func() (OperationReceipt, error) { return store.Query("interrupted") }, func(r OperationReceipt) bool { return r.State == OperationUnknown })
	if !strings.Contains(r.Error, "worker ended without a terminal receipt") || r.ExitCode != nil {
		t.Fatalf("unknown: %+v", r)
	}
	if again, err := store.Submit(ctx, "interrupted", req); err != nil || again.State != OperationUnknown {
		t.Fatalf("resubmit: %+v %v", again, err)
	}
	out, err := operationHelper(t, "query", cfg.StateDir, cfg.Workspace, "interrupted", nil).Output()
	if fresh := helperReceipt(t, out, err); fresh.State != OperationUnknown {
		t.Fatalf("query from a new process: %+v", fresh)
	}
	time.Sleep(time.Second)
	if count, err := os.ReadFile(filepath.Join(ws, "count")); err != nil || string(count) != "x" {
		t.Fatalf("unknown was replayed: %q %v", count, err)
	}
	if _, err = os.Stat(filepath.Join(ws, "late")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("interrupted workload reached late step: %v", err)
	}
}

// The operation outlives the process that submitted it, even when that
// process ran in a kill-on-close job (as under a terminal or a service host)
// that is closed after it exits: the worker breaks away from the job. The
// submitter's Wait returns at once, so the worker inherited none of its
// pipes, and the workload does not see the lock handle variable.
func TestWindowsOperationSurvivesSubmitterExit(t *testing.T) {
	store, cfg := openTestOperations(t)
	script := "Start-Sleep -Milliseconds 3000; Add-Content -NoNewline -Path count -Value x; [Console]::Out.Write('done:' + [string]$env:" + OperationWorkerLockEnv + " + [string]$env:" + OperationWorkerTokenEnv + ")"
	req := OperationRequest{Command: Command{Args: powershell(script)}}
	job, err := newKillOnCloseJob()
	if err != nil {
		t.Fatal(err)
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK},
	}
	if _, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		closeOperationTestHandle(t, job)
		t.Fatal(err)
	}
	submitter := operationHelper(t, "submit", cfg.StateDir, cfg.Workspace, "survivor", &req)
	var stdout, stderr strings.Builder
	submitter.Stdout, submitter.Stderr = &stdout, &stderr
	submitter.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED}
	if err = submitter.Start(); err != nil {
		closeOperationTestHandle(t, job)
		t.Fatal(err)
	}
	if err = assignAndResume(job, uint32(submitter.Process.Pid)); err != nil {
		stopOperationTestProcess(t, submitter)
		closeOperationTestHandle(t, job)
		t.Fatal(err)
	}
	err = submitter.Wait()
	closeOperationTestHandle(t, job) // kills whatever is still in the job
	accepted := helperReceipt(t, []byte(stdout.String()), errors.Join(err, errorFromOutput(stderr.String())))
	if accepted.State != OperationAccepted {
		t.Fatalf("submit: %+v", accepted)
	}
	if r, err := store.Query("survivor"); err != nil || (r.State != OperationAccepted && r.State != OperationRunning) {
		t.Fatalf("after submitter exit: %+v %v", r, err)
	}
	r := waitReceipt(t, func() (OperationReceipt, error) { return store.Query("survivor") }, OperationReceipt.Terminal)
	if r.State != OperationSucceeded || !r.AcceptedAt.Equal(accepted.AcceptedAt) {
		t.Fatalf("receipt: %+v", r)
	}
	waitWorkerReleased(t, store, "survivor")
	if out, err := store.ReadOutput("survivor", "stdout", 0, 64); err != nil || string(out.Data) != "done:" || !out.Complete {
		t.Fatalf("stdout: %+v %v", out, err)
	}
	if count, err := os.ReadFile(filepath.Join(cfg.Workspace, "count")); err != nil || string(count) != "x" {
		t.Fatalf("count: %q %v", count, err)
	}
	out, err := operationHelper(t, "query", cfg.StateDir, cfg.Workspace, "survivor", nil).Output()
	if fresh := helperReceipt(t, out, err); fresh.State != OperationSucceeded || !fresh.AcceptedAt.Equal(accepted.AcceptedAt) {
		t.Fatalf("query from a new process: %+v", fresh)
	}
}

func errorFromOutput(s string) error {
	if s == "" {
		return nil
	}
	return errors.New(s)
}

// The handoff: Submit's byte keeps the reservation live, the worker's byte
// keeps it live after Submit releases, and a worker whose reservation byte
// was already released refuses to run.
func TestWindowsWorkerLockHandoff(t *testing.T) {
	file := filepath.Join(t.TempDir(), "op.lock")
	held, err := lockReservation(file)
	if err != nil {
		t.Fatal(err)
	}
	defer closeOwnedTestResource(t, held)
	if _, err = lockReservation(file); !errors.Is(err, errLockHeld) {
		t.Fatalf("second reservation: got %v, want errLockHeld", err)
	}
	if _, err = tryLockFile(file); !errors.Is(err, errLockHeld) {
		t.Fatalf("query during submit: got %v, want errLockHeld", err)
	}
	self := windows.CurrentProcess()
	var dup windows.Handle
	if err = windows.DuplicateHandle(self, windows.Handle(held.Fd()), self, &dup, 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
		t.Fatal(err)
	}
	worker := os.NewFile(uintptr(dup), file)
	defer closeOwnedTestResource(t, worker)
	if err = adoptWorkerLock(worker); err != nil {
		t.Fatalf("adopt: %v", err)
	}
	var flags uint32
	proc := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetHandleInformation")
	if r, _, e := proc.Call(uintptr(dup), uintptr(unsafe.Pointer(&flags))); r == 0 || flags&windows.HANDLE_FLAG_INHERIT != 0 {
		t.Fatalf("adopted handle stays inheritable: %#x %v", flags, e)
	}
	if err = unlockByte(windows.Handle(held.Fd()), submitLockByte); err != nil {
		t.Fatal(err)
	}
	if _, err = tryLockFile(file); !errors.Is(err, errLockHeld) {
		t.Fatalf("query after handoff: got %v, want errLockHeld", err)
	}
	if err = unlockByte(dup, workerLockByte); err != nil {
		t.Fatal(err)
	}
	late, err := openLockFile(file)
	if err != nil {
		t.Fatal(err)
	}
	lateWorker := os.NewFile(uintptr(late), file)
	defer closeOwnedTestResource(t, lateWorker)
	if err = adoptWorkerLock(lateWorker); err == nil || !strings.Contains(err.Error(), "released before the worker adopted it") {
		t.Fatalf("late adopt: %v", err)
	}
	f, err := tryLockFile(file)
	if err != nil {
		t.Fatalf("refused worker kept its lock: %v", err)
	}
	closeOwnedTestResource(t, f)
}

// A real child worker delayed past handoff must not adopt a later reservation
// of the same ID. The lock order is deterministic: release the old worker only
// after the new reservation holds byte 0, then let the new worker complete.
func TestWindowsLateWorkerCannotAdoptNewReservation(t *testing.T) {
	store, _ := openTestOperations(t)
	id := "late-reuse"
	oldToken := "old-reservation-token"
	oldReq := OperationRequest{Command: Command{Args: powershell("Set-Content -Path old-ran -Value bad")}}
	newReq := OperationRequest{Command: Command{Args: powershell("Add-Content -NoNewline -Path ran -Value $env:GAM_TEST_OPERATION_WORKER_TAG")}}
	lockPath := workerLockFile(store.root, id)
	oldLock, err := lockReservation(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeOwnedTestResource(t, oldLock) })
	oldDir, err := store.dir(id)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(oldDir, 0o700); err != nil {
		t.Fatal(err)
	}
	oldRecord := operationRecord{Request: oldReq, Workspace: store.workspace, WorkspaceID: store.workspaceID, MachineID: store.machineID, Generation: store.generation, WorkerToken: oldToken}
	if err = writeJSON(filepath.Join(oldDir, "request.json"), oldRecord); err == nil {
		err = writeJSON(filepath.Join(oldDir, "receipt.json"), OperationReceipt{ID: id, MachineID: store.machineID, Generation: store.generation, State: OperationAccepted, AcceptedAt: time.Now().UTC()})
	}
	if err != nil {
		t.Fatal(err)
	}
	started, release, done := filepath.Join(t.TempDir(), "started"), filepath.Join(t.TempDir(), "release"), filepath.Join(t.TempDir(), "done")
	newRelease := ""
	t.Cleanup(func() {
		writeOperationTestRelease(t, release)
		if newRelease != "" {
			writeOperationTestRelease(t, newRelease)
		}
	})
	oldCmd := exec.Command(os.Args[0], "operation-worker", "--state-dir", store.root, "--id", id)
	oldCmd.Env = setTestEnvironment(os.Environ(), OperationWorkerTokenEnv, oldToken)
	oldCmd.Env = setTestEnvironment(oldCmd.Env, testWorkerDelayTokenEnv, oldToken)
	oldCmd.Env = setTestEnvironment(oldCmd.Env, testWorkerStartedEnv, started)
	oldCmd.Env = setTestEnvironment(oldCmd.Env, testWorkerReleaseEnv, release)
	oldCmd.Env = setTestEnvironment(oldCmd.Env, testWorkerDoneEnv, done)
	oldCmd.Env = setTestEnvironment(oldCmd.Env, "GAM_TEST_OPERATION_WORKER_TAG", "old")
	if err = startOperationWorkerWithTimeout(oldCmd, oldLock, oldDir, id, oldToken, 150*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	oldExited := make(chan error, 1)
	oldFinished := make(chan struct{})
	go func() {
		oldExited <- oldCmd.Wait()
		close(oldFinished)
	}()
	waitForTestFile(t, started)
	// startOperationWorkerWithTimeout has released byte 0 after the short test
	// timeout. The old child is still alive behind its gate with the inherited
	// handle, exactly as a delayed worker would be.
	if err = os.RemoveAll(oldDir); err != nil {
		t.Fatal(err)
	}
	newStarted, newRelease, newDone := filepath.Join(t.TempDir(), "started"), filepath.Join(t.TempDir(), "release"), filepath.Join(t.TempDir(), "done")
	t.Setenv(testWorkerDelayTokenEnv, "*")
	t.Setenv(testWorkerStartedEnv, newStarted)
	t.Setenv(testWorkerReleaseEnv, newRelease)
	t.Setenv(testWorkerDoneEnv, newDone)
	t.Setenv("GAM_TEST_OPERATION_WORKER_TAG", "new")
	type submitResult struct {
		receipt OperationReceipt
		err     error
	}
	submitted := make(chan submitResult, 1)
	submitFinished := make(chan struct{})
	go func() {
		defer close(submitFinished)
		r, e := store.Submit(context.Background(), id, newReq)
		submitted <- submitResult{receipt: r, err: e}
	}()
	t.Cleanup(func() {
		writeOperationTestRelease(t, release)
		writeOperationTestRelease(t, newRelease)
		select {
		case <-submitFinished:
		case <-time.After(10 * time.Second):
			t.Error("submitter did not finish after releasing test gates")
		}
		select {
		case <-oldFinished:
		case <-time.After(10 * time.Second):
			t.Error("old worker did not finish after releasing test gate")
		}
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(newDone); err == nil {
				return
			} else if !errors.Is(err, os.ErrNotExist) {
				t.Errorf("read new worker completion marker: %v", err)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Error("new worker did not finish after releasing test gate")
	})
	waitForTestFile(t, newStarted)
	newDir, err := store.dir(id)
	if err != nil {
		t.Fatal(err)
	}
	newRecord, err := store.record(newDir)
	if err != nil || newRecord.WorkerToken == oldToken {
		t.Fatalf("new reservation token was not distinct: token=%q err=%v", newRecord.WorkerToken, err)
	}
	// The new Submit has published its reservation and its worker is held at a
	// process barrier. Wake the old process while byte 0 belongs to the new
	// Submit; it may acquire byte 1, but must revalidate the token before it can
	// touch the receipt or execute either reservation's request.
	if probe, lockErr := tryLockFile(lockPath); !errors.Is(lockErr, errLockHeld) {
		if probe != nil {
			closeOwnedTestResource(t, probe)
		}
		t.Fatalf("new reservation did not hold its lock byte: %v", lockErr)
	}
	if err = os.WriteFile(release, []byte("release"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitForTestFile(t, done)
	if message, err := os.ReadFile(done); err != nil || !strings.Contains(string(message), "reservation token mismatch") {
		t.Fatalf("late worker result %q: %v", message, err)
	}
	if err = <-oldExited; err == nil {
		t.Fatal("late worker exited successfully after observing a different reservation")
	}
	if r, err := store.Query(id); err != nil || r.State != OperationAccepted {
		t.Fatalf("late worker polluted new receipt: %+v %v", r, err)
	}
	if _, err = os.Stat(filepath.Join(store.workspace, "old-ran")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("late worker executed old request: %v", err)
	}
	if _, err = os.Stat(filepath.Join(store.workspace, "ran")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("late worker executed new request: %v", err)
	}
	if err = os.WriteFile(newRelease, []byte("release"), 0o600); err != nil {
		t.Fatal(err)
	}
	result := <-submitted
	if result.err != nil || result.receipt.State != OperationAccepted {
		t.Fatalf("new submit: %+v %v", result.receipt, result.err)
	}
	r := waitReceipt(t, func() (OperationReceipt, error) { return store.Query(id) }, OperationReceipt.Terminal)
	if r.State != OperationSucceeded || !r.AcceptedAt.Equal(result.receipt.AcceptedAt) {
		t.Fatalf("new worker receipt: %+v", r)
	}
	waitWorkerReleased(t, store, id)
	if data, err := os.ReadFile(filepath.Join(store.workspace, "ran")); err != nil || string(data) != "new" {
		t.Fatalf("new worker side effect: %q %v", data, err)
	}
	if _, err = os.Stat(filepath.Join(store.workspace, "old-ran")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old worker side effect: %v", err)
	}
}

func setTestEnvironment(env []string, key, value string) []string {
	prefix := key + "="
	filtered := env[:0]
	for _, item := range env {
		if !strings.HasPrefix(item, prefix) {
			filtered = append(filtered, item)
		}
	}
	return append(filtered, prefix+value)
}

func waitForTestFile(t *testing.T, file string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(file); err == nil {
			return
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for test marker %s", file)
}

func makeOperationJob(t *testing.T, flags uint32) windows.Handle {
	t.Helper()
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{LimitFlags: flags},
	}
	if _, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		closeOperationTestHandle(t, job)
		t.Fatal(err)
	}
	return job
}

func startSubmitterInJobs(t *testing.T, state, workspace, id string, req *OperationRequest, jobs ...windows.Handle) (*exec.Cmd, *strings.Builder, *strings.Builder) {
	t.Helper()
	cmd := operationHelper(t, "submit", state, workspace, id, req)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := uint32(cmd.Process.Pid)
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		stopOperationTestProcess(t, cmd)
		t.Fatal(err)
	}
	for _, job := range jobs {
		if err = windows.AssignProcessToJobObject(job, process); err != nil {
			closeOperationTestHandle(t, process)
			stopOperationTestProcess(t, cmd)
			t.Skipf("Job Object assignment unavailable: %v", err)
		}
	}
	closeOperationTestHandle(t, process)
	if err = resumeProcess(pid); err != nil {
		stopOperationTestProcess(t, cmd)
		t.Fatal(err)
	}
	return cmd, &stdout, &stderr
}

func TestWindowsOperationInNonBreakawayJobBecomesUnknown(t *testing.T) {
	store, cfg := openTestOperations(t)
	id := "no-breakaway"
	req := OperationRequest{Command: Command{Args: powershell("[Console]::Out.Write('ready'); Start-Sleep -Seconds 30; Add-Content -NoNewline -Path late -Value x")}}
	job := makeOperationJob(t, windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE)
	defer func() {
		if job != 0 {
			closeOperationTestHandle(t, job)
		}
	}()
	cmd, stdout, stderr := startSubmitterInJobs(t, cfg.StateDir, cfg.Workspace, id, &req, job)
	if err := cmd.Wait(); err != nil {
		t.Fatalf("submit helper: %v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
	}
	accepted := helperReceipt(t, []byte(stdout.String()), nil)
	if accepted.State != OperationAccepted {
		t.Fatalf("submit: %+v", accepted)
	}
	waitReceipt(t, func() (OperationReceipt, error) {
		r, err := store.Query(id)
		if err != nil || r.State != OperationRunning {
			return r, err
		}
		out, err := store.ReadOutput(id, "stdout", 0, 16)
		if err == nil && string(out.Data) == "ready" {
			return r, nil
		}
		r.State = OperationAccepted
		return r, err
	}, func(r OperationReceipt) bool { return r.State == OperationRunning })
	closeOperationTestHandle(t, job)
	job = 0
	r := waitReceipt(t, func() (OperationReceipt, error) { return store.Query(id) }, func(r OperationReceipt) bool { return r.State == OperationUnknown })
	t.Logf("current non-breakaway Job: accepted=%s, after job close=%s", accepted.State, r.State)
	if r.State != OperationUnknown {
		t.Fatalf("after Job close: %+v", r)
	}
	if again, err := store.Submit(context.Background(), id, req); err != nil || again.State != OperationUnknown {
		t.Fatalf("unknown operation replayed: %+v %v", again, err)
	}
	if _, err := os.Stat(filepath.Join(cfg.Workspace, "late")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("killed workload reached late step: %v", err)
	}
}

// Nested Job behavior is determined by Windows' effective job limits. The
// inner job permits breakaway but the outer one does not; observe whether the
// worker fails to start, remains subject to job-close termination, or escapes
// under the platform's nested-job rules rather than assuming one outcome.
func TestWindowsOperationNestedOuterJobDeniesBreakaway(t *testing.T) {
	store, cfg := openTestOperations(t)
	outer := makeOperationJob(t, windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE)
	defer func() {
		if outer != 0 {
			closeOperationTestHandle(t, outer)
		}
	}()
	inner := makeOperationJob(t, windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE|windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK)
	defer func() {
		if inner != 0 {
			closeOperationTestHandle(t, inner)
		}
	}()
	id := "nested-job"
	req := OperationRequest{Command: Command{Args: powershell("while (-not (Test-Path release)) { Start-Sleep -Milliseconds 25 }; Add-Content -NoNewline -Path ran -Value x")}}
	cmd, stdout, stderr := startSubmitterInJobs(t, cfg.StateDir, cfg.Workspace, id, &req, outer, inner)
	if err := cmd.Wait(); err != nil {
		t.Fatalf("submit helper: %v stdout=%q stderr=%q", err, stdout.String(), stderr.String())
	}
	accepted := helperReceipt(t, []byte(stdout.String()), nil)
	if accepted.State != OperationAccepted && accepted.State != OperationFailed {
		t.Fatalf("submit result: %+v", accepted)
	}
	// Close both handles only after the helper has returned. Depending on the
	// effective nested-job limits, Windows may reject worker creation or allow
	// it to start and then terminate it with the jobs.
	closeOperationTestHandle(t, inner)
	inner = 0
	closeOperationTestHandle(t, outer)
	outer = 0
	if err := os.WriteFile(filepath.Join(cfg.Workspace, "release"), []byte("release"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := waitReceipt(t, func() (OperationReceipt, error) { return store.Query(id) }, func(r OperationReceipt) bool {
		return r.State == OperationUnknown || r.Terminal()
	})
	t.Logf("nested Job outcome after closing both Jobs: %s (submit receipt: %s)", r.State, accepted.State)
	if r.State != OperationUnknown && r.State != OperationFailed {
		t.Fatalf("after nested Job close: %+v", r)
	}
	before, err := os.ReadFile(filepath.Join(cfg.Workspace, "ran"))
	if errors.Is(err, os.ErrNotExist) {
		before, err = nil, nil
	}
	if err != nil || (string(before) != "" && string(before) != "x") {
		t.Fatalf("unexpected nested Job side effect %q: %v", before, err)
	}
	if again, err := store.Submit(context.Background(), id, req); err != nil || again.State != r.State {
		t.Fatalf("nested operation replay: %+v (original %+v) %v", again, r, err)
	}
	time.Sleep(500 * time.Millisecond)
	after, err := os.ReadFile(filepath.Join(cfg.Workspace, "ran"))
	if errors.Is(err, os.ErrNotExist) {
		after, err = nil, nil
	}
	if err != nil || string(after) != string(before) {
		t.Fatalf("resubmit changed side effect from %q to %q: %v", before, after, err)
	}
}

func TestWindowsInheritedWorkerLock(t *testing.T) {
	t.Setenv(OperationWorkerLockEnv, "")
	if err := os.Unsetenv(OperationWorkerLockEnv); err != nil {
		t.Fatal(err)
	}
	if _, err := InheritedWorkerLock(); err == nil {
		t.Fatal("missing handle accepted")
	}
	for _, value := range []string{"", "x", "0", "-1"} {
		t.Setenv(OperationWorkerLockEnv, value)
		if _, err := InheritedWorkerLock(); err == nil {
			t.Fatalf("handle %q accepted", value)
		}
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer closeOwnedTestResource(t, r)
	defer closeOwnedTestResource(t, w)
	t.Setenv(OperationWorkerLockEnv, fmt.Sprint(r.Fd()))
	if _, err = InheritedWorkerLock(); err == nil {
		t.Fatal("pipe handle accepted")
	}
	// Pass a raw handle: InheritedWorkerLock returns a new *os.File that owns
	// it, as in the worker. A second *os.File for the same handle would close
	// it twice, and the later close could hit an unrelated reused handle.
	name, err := windows.UTF16PtrFromString(filepath.Join(t.TempDir(), "op.lock"))
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(OperationWorkerLockEnv, fmt.Sprint(h))
	got, err := InheritedWorkerLock()
	if err != nil {
		closeOperationTestHandle(t, h)
		t.Fatalf("disk handle: %v", err)
	}
	defer closeOwnedTestResource(t, got)
	if got.Fd() != uintptr(h) {
		t.Fatalf("disk handle: got %v, want %v", got.Fd(), h)
	}
	if _, ok := os.LookupEnv(OperationWorkerLockEnv); ok {
		t.Fatal("lock handle variable left for the workload")
	}
}

// Concurrent receipt reads must not make a receipt replacement fail.
func TestWindowsReceiptReplaceWhileRead(t *testing.T) {
	file := filepath.Join(t.TempDir(), "receipt.json")
	if err := writeJSON(file, OperationReceipt{ID: "r", State: OperationAccepted}); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	readErr := make(chan error, 1)
	go func() {
		for {
			select {
			case <-stop:
				readErr <- nil
				return
			default:
			}
			var r OperationReceipt
			if err := readJSON(file, &r); err != nil {
				readErr <- err
				return
			}
		}
	}()
	for i := 0; i < 300; i++ {
		if err := writeJSON(file, OperationReceipt{ID: "r", State: OperationRunning}); err != nil {
			close(stop)
			t.Fatalf("replace %d: %v", i, errors.Join(err, <-readErr))
		}
	}
	close(stop)
	if err := <-readErr; err != nil {
		t.Fatalf("read: %v", err)
	}
}

func holdReceiptTestHandle(t *testing.T, file string) windows.Handle {
	t.Helper()
	if err := os.WriteFile(file, []byte("complete receipt"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := windows.UTF16PtrFromString(file)
	if err != nil {
		t.Fatal(err)
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestWindowsReceiptReadRecoversFromSharingConflict(t *testing.T) {
	file := filepath.Join(t.TempDir(), "receipt.json")
	h := holdReceiptTestHandle(t, file)
	released := make(chan error, 1)
	t.Cleanup(func() {
		if err := <-released; err != nil {
			t.Errorf("release shared receipt handle: %v", err)
		}
	})
	go func() {
		time.Sleep(10 * time.Millisecond)
		released <- windows.CloseHandle(h)
	}()
	data, err := readFileShared(file)
	if err != nil || string(data) != "complete receipt" {
		t.Fatalf("read during transient sharing conflict: %q %v", data, err)
	}
}

func TestWindowsReceiptReadReturnsPersistentSharingConflict(t *testing.T) {
	file := filepath.Join(t.TempDir(), "receipt.json")
	h := holdReceiptTestHandle(t, file)
	defer closeOperationTestHandle(t, h)
	started := time.Now()
	if _, err := readFileShared(file); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		t.Fatalf("persistent sharing conflict was lost: %v", err)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("persistent sharing conflict exceeded its retry bound: %s", elapsed)
	}
}

func TestWindowsPathInsideDirHandlesCrossVolumeAndCaseInsensitiveVolumes(t *testing.T) {
	cases := []struct {
		name   string
		base   string
		target string
		want   bool
	}{
		{"cross volume", `D:\Gaoge-Agent-Machine`, `C:\Users\alice\AppData\Roaming\gam`, false},
		{"cross volume lowercase", `d:\workspace`, `C:\Users\alice\AppData\Roaming\gam`, false},
		{"same volume nested", `C:\Users\alice`, `C:\Users\alice\AppData\Roaming\gam`, true},
		{"same volume different case", `c:\Users\alice`, `C:\Users\alice\AppData\Roaming\gam`, true},
		{"same volume equal", `C:\Users\alice\gam-workspace`, `C:\Users\alice\gam-workspace`, true},
		{"same volume sibling", `C:\Users\alice\gam-workspace`, `C:\Users\alice\AppData\Roaming\gam`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := pathInsideDir(tc.base, tc.target)
			if err != nil {
				t.Fatalf("pathInsideDir(%q, %q) unexpected error: %v", tc.base, tc.target, err)
			}
			if got != tc.want {
				t.Fatalf("pathInsideDir(%q, %q) = %v, want %v", tc.base, tc.target, got, tc.want)
			}
		})
	}
}
