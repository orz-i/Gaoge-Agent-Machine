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
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
)

const (
	MaxOperationInput      = 8 << 20
	MaxOperationOutput     = 8 << 20  // per stream; excess output is discarded
	MaxCommandResultOutput = 16 << 10 // per stream per command; durable output keeps its own limit
	MaxOutputChunk         = 1 << 20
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

type OperationState = v1.OperationState

const (
	OperationAccepted  = v1.OperationAccepted
	OperationRunning   = v1.OperationRunning
	OperationSucceeded = v1.OperationSucceeded
	OperationFailed    = v1.OperationFailed
	OperationCancelled = v1.OperationCancelled
	OperationUnknown   = v1.OperationUnknown
)

type OperationRequest = v1.OperationRequest

type CommandResult = v1.CommandResult

type OperationReceipt = v1.OperationReceipt

type OutputChunk = v1.OutputChunk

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

func sameOperationRecord(a, b operationRecord) bool {
	// The token identifies one published reservation, not the caller's request.
	return a.Workspace == b.Workspace && a.WorkspaceID == b.WorkspaceID &&
		a.MachineID == b.MachineID && a.Generation == b.Generation &&
		a.Request.Command.Dir == b.Request.Command.Dir &&
		slices.Equal(a.Request.Command.Args, b.Request.Command.Args) &&
		a.Request.TimeoutMS == b.Request.TimeoutMS &&
		a.Request.ContinueOnError == b.Request.ContinueOnError &&
		slices.EqualFunc(a.Request.Commands, b.Request.Commands, func(a, b Command) bool {
			return a.Dir == b.Dir && slices.Equal(a.Args, b.Args)
		}) &&
		bytes.Equal(a.Request.Input, b.Request.Input)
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
	root, err := prepareOperationStateDir(workspace, cfg.StateDir)
	if err != nil {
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

// resolveOperationStateDir resolves existing ancestors without creating state
// beneath a workspace symlink. missing counts the directories still to create.
func resolveOperationStateDir(stateDir string) (root string, missing int, err error) {
	if stateDir == "" {
		return "", 0, errors.New("operation state directory required")
	}
	// Resolve the existing ancestor before creating anything; refuse state
	// nested in the workspace even if a parent is a symlink.
	root, err = filepath.Abs(stateDir)
	if err != nil {
		return "", 0, err
	}
	parent := root
	var components []string
	for {
		resolved, e := filepath.EvalSymlinks(parent)
		if e == nil {
			root = resolved
			for i := len(components) - 1; i >= 0; i-- {
				root = filepath.Join(root, components[i])
			}
			return root, len(components), nil
		}
		if !errors.Is(e, os.ErrNotExist) {
			return "", 0, e
		}
		next := filepath.Dir(parent)
		if next == parent {
			return "", 0, e
		}
		components = append(components, filepath.Base(parent))
		parent = next
	}
}

func pathInsideDir(base, target string) (bool, error) {
	if !strings.EqualFold(filepath.VolumeName(base), filepath.VolumeName(target)) {
		return false, nil
	}
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false, err
	}
	return filepath.IsLocal(rel), nil
}

func prepareOperationStateDir(workspace, stateDir string) (string, error) {
	root, missing, err := resolveOperationStateDir(stateDir)
	if err != nil {
		return "", err
	}
	inside, err := pathInsideDir(workspace, root)
	if err != nil {
		return "", err
	}
	if inside {
		return "", errors.New("operation state must be outside the workspace")
	}
	if err = platform.MkdirAllPrivate(root); err != nil {
		return "", err
	}
	// Persist the state directory and each newly created ancestor before
	// any reservation can be published beneath it.
	for p, i := root, 0; i <= max(1, missing); p, i = filepath.Dir(p), i+1 {
		if err = syncDir(p); err != nil {
			return "", err
		}
	}
	if err = platform.CheckPrivateDir(root); errors.Is(err, platform.ErrNotPrivate) {
		return "", errors.New("operation state directory must be private (" + platform.NotPrivateReason(err, "0700") + ")")
	} else if err != nil {
		return "", err
	}
	return root, nil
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

func writeJSON(file string, value any) (err error) {
	f, err := os.CreateTemp(filepath.Dir(file), ".gam-record-")
	if err != nil {
		return err
	}
	defer func() {
		if cleanupErr := os.Remove(f.Name()); !errors.Is(cleanupErr, os.ErrNotExist) {
			err = errors.Join(err, cleanupErr)
		}
	}()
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

// OperationCommands validates the command selection and the timeout, returning
// commands in execution order without modifying the caller's request.
func OperationCommands(req OperationRequest) ([]Command, error) {
	if len(req.Command.Args) > 0 && len(req.Commands) > 0 {
		return nil, errors.New("command and commands are mutually exclusive")
	}
	if req.TimeoutMS != 0 && (req.TimeoutMS < 100 || req.TimeoutMS > 600000) {
		return nil, errors.New("timeout_ms must be 0 or between 100 and 600000")
	}
	cmds := req.Commands
	if len(cmds) == 0 {
		cmds = []Command{req.Command}
	}
	if len(cmds) > 16 {
		return nil, errors.New("commands must contain 1..16 commands")
	}
	for _, cmd := range cmds {
		if len(cmd.Args) == 0 || cmd.Args[0] == "" {
			return nil, errors.New("command argv required")
		}
	}
	return cmds, nil
}

func normalizeOperation(req OperationRequest) (OperationRequest, error) {
	cmds, err := OperationCommands(req)
	if err != nil {
		return req, err
	}
	cmds = slices.Clone(cmds)
	for i := range cmds {
		if cmds[i].Dir == "" {
			cmds[i].Dir = "."
		}
		if cmds[i].Dir, err = localPath(cmds[i].Dir); err != nil {
			return req, err
		}
	}
	if len(req.Commands) > 0 {
		req.Commands = cmds
	} else {
		req.Command = cmds[0]
	}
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

func (s *Operations) Query(id string) (receipt OperationReceipt, err error) {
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
	defer func() { err = errors.Join(err, lock.Close()) }()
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
	return readOperationOutput(filepath.Join(dir, stream), offset, limit, r.Terminal())
}

func readOperationOutput(file string, offset int64, limit int, terminal bool) (chunk OutputChunk, err error) {
	f, err := os.Open(file)
	if errors.Is(err, os.ErrNotExist) {
		if offset != 0 {
			return OutputChunk{}, errors.New("offset beyond output")
		}
		return OutputChunk{Complete: terminal}, nil
	}
	if err != nil {
		return OutputChunk{}, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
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
	return OutputChunk{Data: buf[:n], NextOffset: next, Complete: terminal && next >= info.Size()}, nil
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
