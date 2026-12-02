package machine

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"time"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

const (
	MaxOperationInput  = 8 << 20
	MaxOperationOutput = 8 << 20 // per stream; excess output is discarded
	MaxOutputChunk     = 1 << 20
)

var (
	ErrOperationConflict  = errors.New("operation ID is already bound to another request or generation")
	ErrOperationUnknown   = errors.New("operation outcome unknown")
	ErrInvalidOperationID = errors.New("invalid operation ID")
	errLockHeld           = errors.New("file lock is held by another owner")
	operationID           = regexp.MustCompile("^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$")
)

// OperationWorkerTokenEnv carries a per-reservation nonce to its detached
// worker. It fences a delayed worker from adopting a later reservation that
// reuses the same operation ID and lock file.
const OperationWorkerTokenEnv = "GAM_OPERATION_WORKER_TOKEN"

type OperationState string

const (
	OperationAccepted  OperationState = "accepted"
	OperationRunning   OperationState = "running"
	OperationSucceeded OperationState = "succeeded"
	OperationFailed    OperationState = "failed"
	OperationCancelled OperationState = "cancelled"
	OperationUnknown   OperationState = "unknown"
)

type OperationRequest struct {
	Command Command `json:"command"`
	Input   []byte  `json:"input,omitempty"`
}

type OperationReceipt struct {
	ID              string         `json:"id"`
	MachineID       string         `json:"machine_id,omitempty"`
	Generation      string         `json:"generation,omitempty"`
	State           OperationState `json:"state"`
	AcceptedAt      time.Time      `json:"accepted_at"`
	StartedAt       time.Time      `json:"started_at"`
	FinishedAt      time.Time      `json:"finished_at"`
	ExitCode        *int           `json:"exit_code,omitempty"`
	Signal          string         `json:"signal,omitempty"`
	Error           string         `json:"error,omitempty"`
	StdoutTruncated bool           `json:"stdout_truncated,omitempty"`
	StderrTruncated bool           `json:"stderr_truncated,omitempty"`
}

func (r OperationReceipt) Terminal() bool {
	return r.State == OperationSucceeded || r.State == OperationFailed || r.State == OperationCancelled
}

type OutputChunk struct {
	Data       []byte `json:"data"`
	NextOffset int64  `json:"next_offset"`
	Complete   bool   `json:"complete"`
}

type OperationConfig struct {
	StateDir   string
	Workspace  string
	WorkerPath string // absolute path to the GAM CLI; only needed for submission
	MachineID  string // optional external machine identity
	Generation string // required with external machine identity
}

// Operations is a single-machine, local durable operation store. The store
// directory must be private to the trusted executor and outside the workspace.
// No process identity is inferred from a PID, and interrupted workers are
// never replayed. Worker liveness is represented by an OS-held file lock.
type Operations struct {
	root, workspace, worker, machineID, generation, workspaceID string
}

type operationRecord struct {
	Request     OperationRequest `json:"request"`
	Workspace   string           `json:"workspace"`
	WorkspaceID string           `json:"workspace_id"`
	MachineID   string           `json:"machine_id"`
	Generation  string           `json:"generation"`
	WorkerToken string           `json:"worker_token"`
}

func newOperationWorkerToken() (string, error) {
	var token [32]byte
	if _, err := rand.Read(token[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(token[:]), nil
}

func readWorkerRecord(dir, workerToken string) (operationRecord, error) {
	var rec operationRecord
	if err := readJSON(filepath.Join(dir, "request.json"), &rec); err != nil {
		return rec, err
	}
	if rec.WorkerToken != workerToken {
		return rec, errors.New("operation worker reservation token mismatch")
	}
	return rec, nil
}

// operationWorkerReady reports whether this reservation's worker has
// validated its token and advanced the durable receipt. A held lock byte by
// itself is not an acknowledgement: a delayed worker for a removed
// reservation can still hold that byte while a new reservation is starting.
func operationWorkerReady(dir, id, workerToken string) bool {
	rec, err := readWorkerRecord(dir, workerToken)
	if err != nil {
		return false
	}
	var r OperationReceipt
	if err = readJSON(filepath.Join(dir, "receipt.json"), &r); err != nil {
		return false
	}
	if r.ID != id || r.MachineID != rec.MachineID || r.Generation != rec.Generation ||
		(r.State != OperationRunning && !r.Terminal()) {
		return false
	}
	current, err := readWorkerRecord(dir, workerToken)
	return err == nil && sameOperationRecord(rec, current)
}

func sameOperationRecord(a, b operationRecord) bool {
	// The token identifies one published reservation, not the caller's request.
	a.WorkerToken, b.WorkerToken = "", ""
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Equal(x, y)
}

func workspaceIdentity(dir string) (string, error) {
	st, err := os.Stat(dir)
	if err != nil {
		return "", err
	}
	if !st.IsDir() {
		return "", errors.New("workspace must be a directory")
	}
	id, err := fileIdentity(dir, st)
	if err != nil {
		return "", err
	}
	return dir + ":" + id, nil
}

func canonicalDir(dir string) (string, error) {
	if dir == "" {
		return "", errors.New("directory required")
	}
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(absolute)
}

func OpenOperations(cfg OperationConfig) (*Operations, error) {
	workspace, err := canonicalDir(cfg.Workspace)
	if err != nil {
		return nil, err
	}
	wsID, err := workspaceIdentity(workspace)
	if err != nil {
		return nil, err
	}
	if cfg.StateDir == "" {
		return nil, errors.New("operation state directory required")
	}
	// Resolve the existing ancestor before creating anything; refuse state
	// nested in the workspace even if a parent is a symlink.
	root, err := filepath.Abs(cfg.StateDir)
	if err != nil {
		return nil, err
	}
	parent := root
	var missing []string
	for {
		resolved, e := filepath.EvalSymlinks(parent)
		if e == nil {
			root = resolved
			for i := len(missing) - 1; i >= 0; i-- {
				root = filepath.Join(root, missing[i])
			}
			break
		}
		if !errors.Is(e, os.ErrNotExist) {
			return nil, e
		}
		next := filepath.Dir(parent)
		if next == parent {
			return nil, e
		}
		missing = append(missing, filepath.Base(parent))
		parent = next
	}
	rel, err := filepath.Rel(workspace, root)
	if err != nil {
		return nil, err
	}
	if filepath.IsLocal(rel) {
		return nil, errors.New("operation state must be outside the workspace")
	}
	if err = platform.MkdirAllPrivate(root); err != nil {
		return nil, err
	}
	// Persist the state directory and each newly created ancestor before
	// any reservation can be published beneath it.
	for p, i := root, 0; i <= max(1, len(missing)); p, i = filepath.Dir(p), i+1 {
		if err = syncDir(p); err != nil {
			return nil, err
		}
	}
	if err = platform.CheckPrivateDir(root); errors.Is(err, platform.ErrNotPrivate) {
		return nil, errors.New("operation state directory must be private (" + platform.NotPrivateReason(err, "0700") + ")")
	} else if err != nil {
		return nil, err
	}
	mid, gen := cfg.MachineID, cfg.Generation
	if mid == "" {
		mid, gen = wsID, wsID
	} else if gen == "" {
		return nil, errors.New("machine generation required")
	}
	return &Operations{root: root, workspace: workspace, worker: cfg.WorkerPath, machineID: mid, generation: gen, workspaceID: wsID}, nil
}

// validOperationID reports whether id is an operation ID that names its own
// directory in the store. filepath.IsLocal rejects names that Windows reserves
// for devices, such as NUL or COM1 in any letter case, which would otherwise
// resolve to a device rather than to ROOT\ID; on Unix it accepts every ID
// that matches the pattern.
func validOperationID(id string) bool {
	return operationID.MatchString(id) && filepath.IsLocal(id)
}

func (s *Operations) dir(id string) (string, error) {
	if !validOperationID(id) {
		return "", ErrInvalidOperationID
	}
	return filepath.Join(s.root, operationDirName(id)), nil
}

func writeJSON(file string, value any) error {
	f, err := os.CreateTemp(filepath.Dir(file), ".gam-record-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(value)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err = errors.Join(err, closeErr); err != nil {
		return err
	}
	if err = replaceFile(f.Name(), file); err != nil {
		return err
	}
	return syncDir(filepath.Dir(file))
}

func readJSON(file string, value any) error {
	data, err := readFileShared(file)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, value)
}

func normalizeOperation(req OperationRequest) (OperationRequest, error) {
	if len(req.Command.Args) == 0 || req.Command.Args[0] == "" {
		return req, errors.New("command argv required")
	}
	if req.Command.Dir == "" {
		req.Command.Dir = "."
	}
	dir, err := localPath(req.Command.Dir)
	if err != nil {
		return req, err
	}
	req.Command.Dir = dir
	if len(req.Input) > MaxOperationInput {
		return req, ErrUploadLimit
	}
	if len(req.Input) == 0 {
		req.Input = nil
	}
	return req, nil
}

func (s *Operations) record(dir string) (operationRecord, error) {
	var r operationRecord
	if err := readJSON(filepath.Join(dir, "request.json"), &r); err != nil {
		return r, err
	}
	if r.MachineID != s.machineID {
		return r, ErrOperationConflict
	}
	return r, nil
}

func unknownReceipt(id string, r OperationReceipt, err error) OperationReceipt {
	r.ID = id
	r.State = OperationUnknown
	r.Error = err.Error()
	return r
}

// Submit reserves the ID before dispatch. Repeated identical submissions
// return the existing receipt, even after process exit. A reservation whose
// worker outcome is unknown is never launched again.
func (s *Operations) Submit(ctx context.Context, id string, req OperationRequest) (OperationReceipt, error) {
	dir, err := s.dir(id)
	if err != nil {
		return OperationReceipt{}, err
	}
	req, err = normalizeOperation(req)
	if err != nil {
		return OperationReceipt{}, err
	}
	if err = ctx.Err(); err != nil {
		return OperationReceipt{}, err
	}
	// Serialize reservations across clients, but never hold this lock while
	// the workload runs.
	global, err := lockFile(filepath.Join(s.root, ".submit.lock"))
	if err != nil {
		return OperationReceipt{}, err
	}
	defer global.Close()
	record := operationRecord{Request: req, Workspace: s.workspace, WorkspaceID: s.workspaceID, MachineID: s.machineID, Generation: s.generation}
	if _, err = os.Stat(dir); err == nil {
		old, e := s.record(dir)
		if e != nil {
			if errors.Is(e, ErrOperationConflict) {
				return OperationReceipt{}, e
			}
			return unknownReceipt(id, OperationReceipt{}, e), ErrOperationUnknown
		}
		if !sameOperationRecord(old, record) {
			return OperationReceipt{}, ErrOperationConflict
		}
		return s.Query(id)
	} else if !errors.Is(err, os.ErrNotExist) {
		return OperationReceipt{}, err
	}
	if !filepath.IsAbs(s.worker) {
		return OperationReceipt{}, errors.New("absolute GAM worker path required")
	}
	if err = operationWorkerSupported(); err != nil {
		return OperationReceipt{}, err
	}
	if err = ctx.Err(); err != nil {
		return OperationReceipt{}, err
	}
	workerToken, err := newOperationWorkerToken()
	if err != nil {
		return OperationReceipt{}, err
	}
	record.WorkerToken = workerToken
	// Stage the complete reservation privately. A failed pre-dispatch
	// write cannot publish an incomplete public operation ID.
	stage, err := os.MkdirTemp(s.root, ".reservation-")
	if err != nil {
		return OperationReceipt{}, err
	}
	defer os.RemoveAll(stage)
	receipt := OperationReceipt{ID: id, MachineID: s.machineID, Generation: s.generation, State: OperationAccepted, AcceptedAt: time.Now().UTC()}
	unknown := func(e error) (OperationReceipt, error) {
		return unknownReceipt(id, receipt, e), errors.Join(ErrOperationUnknown, e)
	}
	// The worker lock is held before the reservation is published, so a
	// published reservation is never observed without a live lock. On Unix
	// the lock is inside the staged directory; Windows cannot rename a
	// directory holding an open file, so there it is a sibling of the
	// operation directory (see operation_worker_windows.go).
	workerLock, err := lockReservation(stagedWorkerLockFile(s.root, stage, id))
	if err != nil {
		return OperationReceipt{}, err
	}
	defer workerLock.Close() // the worker holds the lock after handoff
	if err = writeJSON(filepath.Join(stage, "request.json"), record); err != nil {
		return OperationReceipt{}, err
	}
	if err = writeJSON(filepath.Join(stage, "receipt.json"), receipt); err != nil {
		return OperationReceipt{}, err
	}
	if err = ctx.Err(); err != nil {
		return OperationReceipt{}, err
	}
	if err = os.Rename(stage, dir); err != nil {
		return OperationReceipt{}, err
	}
	if err = syncDir(s.root); err != nil {
		// No worker has been started. Remove only our own newly published
		// reservation; if cleanup is uncertain, preserve unknown semantics.
		if cleanup := errors.Join(os.RemoveAll(dir), syncDir(s.root)); cleanup != nil {
			return unknown(errors.Join(err, cleanup))
		}
		return OperationReceipt{}, err
	}
	cmd := exec.Command(s.worker, "operation-worker", "--state-dir", s.root, "--id", id)
	cmd.Env = append(cmd.Environ(), OperationWorkerTokenEnv+"="+workerToken)
	if err = startOperationWorker(cmd, workerLock, dir, id, workerToken); err != nil {
		receipt.State = OperationFailed
		receipt.Error = err.Error()
		receipt.FinishedAt = time.Now().UTC()
		if e := writeJSON(filepath.Join(dir, "receipt.json"), receipt); e != nil {
			return unknown(errors.Join(err, e))
		}
		return receipt, nil
	}
	go func() { _ = cmd.Wait() }()
	return receipt, nil
}

func (s *Operations) Query(id string) (OperationReceipt, error) {
	dir, err := s.dir(id)
	if err != nil {
		return OperationReceipt{}, err
	}
	if _, err = os.Stat(dir); err != nil {
		return OperationReceipt{}, err
	}
	if _, err = s.record(dir); err != nil {
		if errors.Is(err, ErrOperationConflict) {
			return OperationReceipt{}, err
		}
		return unknownReceipt(id, OperationReceipt{}, err), nil
	}
	var r OperationReceipt
	file := filepath.Join(dir, "receipt.json")
	if err = readJSON(file, &r); err != nil {
		return unknownReceipt(id, r, err), nil
	}
	if r.Terminal() {
		return r, nil
	}
	lock, err := tryLockFile(workerLockFile(s.root, id))
	if errors.Is(err, errLockHeld) {
		return r, nil
	}
	if err != nil {
		return unknownReceipt(id, r, err), nil
	}
	defer lock.Close()
	// The worker can finish and release its lock between the first read
	// and the lock acquisition. Re-read before declaring a lost outcome.
	if err = readJSON(file, &r); err != nil {
		return unknownReceipt(id, r, err), nil
	}
	if r.Terminal() {
		return r, nil
	}
	return unknownReceipt(id, r, errors.New("worker ended without a terminal receipt")), nil
}

// Cancel requests cooperative cancellation from the live supervisor, which
// terminates the process group and records the observed exit. It never kills
// an unverified PID or mistakes a lost supervisor for cancellation.
func (s *Operations) Cancel(ctx context.Context, id string) (OperationReceipt, error) {
	dir, err := s.dir(id)
	if err != nil {
		return OperationReceipt{}, err
	}
	r, err := s.Query(id)
	if err != nil || r.Terminal() || r.State == OperationUnknown {
		return r, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "cancel"), os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return r, err
	}
	if err = errors.Join(f.Sync(), f.Close()); err != nil {
		return r, err
	}
	if err = syncDir(dir); err != nil {
		return r, err
	}
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		r, err = s.Query(id)
		if err != nil || r.Terminal() || r.State == OperationUnknown {
			return r, err
		}
		select {
		case <-ctx.Done():
			return r, ctx.Err()
		case <-tick.C:
		}
	}
}

func (s *Operations) ReadOutput(id, stream string, offset int64, limit int) (OutputChunk, error) {
	if stream != "stdout" && stream != "stderr" {
		return OutputChunk{}, errors.New("stream must be stdout or stderr")
	}
	if offset < 0 || limit <= 0 || limit > MaxOutputChunk {
		return OutputChunk{}, errors.New("invalid output range")
	}
	dir, err := s.dir(id)
	if err != nil {
		return OutputChunk{}, err
	}
	r, err := s.Query(id)
	if err != nil {
		return OutputChunk{}, err
	}
	f, err := os.Open(filepath.Join(dir, stream))
	if errors.Is(err, os.ErrNotExist) {
		if offset != 0 {
			return OutputChunk{}, errors.New("offset beyond output")
		}
		return OutputChunk{Complete: r.Terminal()}, nil
	}
	if err != nil {
		return OutputChunk{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return OutputChunk{}, err
	}
	if offset > info.Size() {
		return OutputChunk{}, errors.New("offset beyond output")
	}
	buf := make([]byte, limit)
	n, err := f.ReadAt(buf, offset)
	if err != nil && !errors.Is(err, io.EOF) {
		return OutputChunk{}, err
	}
	next := offset + int64(n)
	return OutputChunk{Data: buf[:n], NextOffset: next, Complete: r.Terminal() && next >= info.Size()}, nil
}

type limitedOperationWriter struct {
	w         io.Writer
	left      int64
	truncated bool
}

func (w *limitedOperationWriter) Write(p []byte) (int, error) {
	original := len(p)
	if int64(len(p)) > w.left {
		p = p[:int(w.left)]
		w.truncated = true
	}
	if len(p) > 0 {
		n, err := w.w.Write(p)
		w.left -= int64(n)
		if err != nil {
			return n, err
		}
		if n != len(p) {
			return n, io.ErrShortWrite
		}
	}
	return original, nil
}

// RunOperationWorker is the private CLI worker entry. The caller must supply
// the inherited descriptor from Submit; the lock is retained until the
// terminal receipt has been written. A process crash leaves an unknown
// outcome, rather than a new execution entitlement.
func RunOperationWorker(root, id string, lock *os.File) error {
	return runOperationWorker(root, id, lock, nil)
}

// runOperationWorker keeps the post-token-check seam private so Windows tests
// can pause a real worker immediately before lock adoption.
func runOperationWorker(root, id string, lock *os.File, beforeAdopt func() error) error {
	if lock == nil {
		return errors.New("worker lock descriptor required")
	}
	defer lock.Close()
	workerToken, ok := os.LookupEnv(OperationWorkerTokenEnv)
	_ = os.Unsetenv(OperationWorkerTokenEnv)
	if !ok || workerToken == "" {
		return errors.New("operation worker reservation token not provided")
	}
	if !validOperationID(id) {
		return ErrInvalidOperationID
	}
	dir := filepath.Join(root, operationDirName(id))
	got, err := lock.Stat()
	if err != nil {
		return err
	}
	want, err := os.Stat(workerLockFile(root, id))
	if err != nil {
		return err
	}
	if !os.SameFile(got, want) {
		return errors.New("invalid worker lock")
	}
	// Check before taking the shared per-ID worker byte so a worker delayed
	// past its handoff cannot temporarily impersonate a later reservation.
	if _, err = readWorkerRecord(dir, workerToken); err != nil {
		return err
	}
	if beforeAdopt != nil {
		if err = beforeAdopt(); err != nil {
			return err
		}
	}
	if err = adoptWorkerLock(lock); err != nil {
		return err
	}
	var rec operationRecord
	var r OperationReceipt
	// The directory may have been replaced while this worker waited for the
	// shared lock. Revalidate after acquiring it before touching the receipt or
	// running any command.
	if rec, err = readWorkerRecord(dir, workerToken); err != nil {
		return err
	}
	receiptFile := filepath.Join(dir, "receipt.json")
	if err = readJSON(receiptFile, &r); err != nil {
		return err
	}
	if r.State != OperationAccepted || r.ID != id || r.MachineID != rec.MachineID || r.Generation != rec.Generation {
		return errors.New("operation is not an accepted worker reservation")
	}
	finish := func(state OperationState, e error) error {
		r.State = state
		r.FinishedAt = time.Now().UTC()
		if e != nil {
			r.Error = e.Error()
		}
		return writeJSON(receiptFile, r)
	}
	cancelled := func() bool {
		_, e := os.Stat(filepath.Join(dir, "cancel"))
		return e == nil
	}
	if cancelled() {
		return finish(OperationCancelled, nil)
	}
	wsID, err := workspaceIdentity(rec.Workspace)
	if err != nil || wsID != rec.WorkspaceID {
		return finish(OperationFailed, errors.Join(errors.New("workspace changed before dispatch"), err))
	}
	m, err := OpenLocal(rec.Workspace)
	if err != nil {
		return finish(OperationFailed, err)
	}
	defer m.Close()
	stdout, err := os.OpenFile(filepath.Join(dir, "stdout"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return finish(OperationFailed, err)
	}
	defer stdout.Close()
	stderr, err := os.OpenFile(filepath.Join(dir, "stderr"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return finish(OperationFailed, err)
	}
	defer stderr.Close()
	out := &limitedOperationWriter{w: stdout, left: MaxOperationOutput}
	errOut := &limitedOperationWriter{w: stderr, left: MaxOperationOutput}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for {
			if cancelled() {
				cancel()
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	if cancelled() {
		cancel()
	}
	r.State = OperationRunning
	if err = writeJSON(receiptFile, r); err != nil {
		cancel()
		<-watchDone
		return err
	}
	result, runErr := m.Run(ctx, rec.Request.Command, Streams{Stdin: bytes.NewReader(rec.Request.Input), Stdout: out, Stderr: errOut})
	cancel()
	<-watchDone
	r.StdoutTruncated = out.truncated
	r.StderrTruncated = errOut.truncated
	if !result.StartedAt.IsZero() {
		r.StartedAt = result.StartedAt
		code := result.ExitCode
		r.ExitCode = &code
		r.Signal = result.Signal
	}
	logErr := errors.Join(stdout.Sync(), stderr.Sync())
	runErr = errors.Join(runErr, logErr)
	if result.Cancelled || (result.StartedAt.IsZero() && errors.Is(runErr, context.Canceled)) {
		return finish(OperationCancelled, logErr)
	}
	if runErr != nil || result.ExitCode != 0 {
		return finish(OperationFailed, runErr)
	}
	return finish(OperationSucceeded, nil)
}
