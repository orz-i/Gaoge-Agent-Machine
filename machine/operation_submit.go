package machine

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// errOperationWorkerStarted fences errors after dispatch: the submitter must
// preserve an unknown outcome rather than overwrite a live worker's receipt.
var errOperationWorkerStarted = errors.New("operation worker already started")

// Submit reserves the ID before dispatch. Repeated identical submissions
// return the existing receipt, even after process exit. A reservation whose
// worker outcome is unknown is never launched again.
func (s *Operations) Submit(ctx context.Context, id string, req OperationRequest) (receipt OperationReceipt, err error) {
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
	defer func() { err = errors.Join(err, global.Close()) }()
	record := operationRecord{Request: req, Workspace: s.workspace, WorkspaceID: s.workspaceID, MachineID: s.machineID, Generation: s.generation}
	if _, err = os.Stat(dir); err == nil {
		return s.existingOperation(id, dir, record)
	} else if !errors.Is(err, os.ErrNotExist) {
		return OperationReceipt{}, err
	}
	return s.submitNewOperation(ctx, id, dir, record)
}

func (s *Operations) existingOperation(id, dir string, record operationRecord) (OperationReceipt, error) {
	old, err := s.record(dir)
	if err != nil {
		if errors.Is(err, ErrOperationConflict) {
			return OperationReceipt{}, err
		}
		return unknownReceipt(id, OperationReceipt{}, err), errors.Join(ErrOperationUnknown, err)
	}
	if !sameOperationRecord(old, record) {
		return OperationReceipt{}, ErrOperationConflict
	}
	return s.queryReceipt(id, dir)
}

func (s *Operations) submitNewOperation(ctx context.Context, id, dir string, record operationRecord) (receipt OperationReceipt, err error) {
	if !filepath.IsAbs(s.worker) {
		return OperationReceipt{}, errors.New("absolute GAM worker path required")
	}
	if err = operationWorkerSupported(); err != nil {
		return OperationReceipt{}, err
	}
	if err = ctx.Err(); err != nil {
		return OperationReceipt{}, err
	}
	record.WorkerToken, err = newOperationWorkerToken()
	if err != nil {
		return OperationReceipt{}, err
	}
	// Stage the complete reservation privately. A failed pre-dispatch
	// write cannot publish an incomplete public operation ID.
	stage, err := os.MkdirTemp(s.root, ".reservation-")
	if err != nil {
		return OperationReceipt{}, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(stage)) }()
	// Hold the worker lock before publication. Unix stages it inside the
	// directory; Windows keeps it beside the directory so the rename can run.
	workerLock, err := lockReservation(stagedWorkerLockFile(s.root, stage, id))
	if err != nil {
		return OperationReceipt{}, err
	}
	// The worker owns its lock after handoff; close only our descriptor.
	defer func() { err = errors.Join(err, workerLock.Close()) }()
	receipt = OperationReceipt{ID: id, MachineID: s.machineID, Generation: s.generation, State: OperationAccepted, AcceptedAt: time.Now().UTC()}
	if err = s.publishOperation(ctx, stage, dir, record, receipt); err != nil {
		if errors.Is(err, ErrOperationUnknown) {
			return unknownReceipt(id, receipt, err), err
		}
		return OperationReceipt{}, err
	}
	return s.dispatchOperation(id, dir, record.WorkerToken, workerLock, receipt)
}

func (s *Operations) publishOperation(ctx context.Context, stage, dir string, record operationRecord, receipt OperationReceipt) error {
	if err := writeJSON(filepath.Join(stage, "request.json"), record); err != nil {
		return err
	}
	if err := writeJSON(filepath.Join(stage, "receipt.json"), receipt); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Rename(stage, dir); err != nil {
		return err
	}
	if err := syncDir(s.root); err != nil {
		// Nothing has been dispatched. Remove only this reservation; uncertain
		// cleanup must retain unknown semantics so it cannot be replayed.
		if cleanup := errors.Join(os.RemoveAll(dir), syncDir(s.root)); cleanup != nil {
			return errors.Join(ErrOperationUnknown, err, cleanup)
		}
		return err
	}
	return nil
}

func (s *Operations) dispatchOperation(id, dir, workerToken string, lock *os.File, receipt OperationReceipt) (OperationReceipt, error) {
	cmd := exec.Command(s.worker, "operation-worker", "--state-dir", s.root, "--id", id)
	cmd.Env = append(cmd.Environ(), OperationWorkerTokenEnv+"="+workerToken)
	err := startOperationWorker(cmd, lock, dir, id, workerToken)
	if err == nil || errors.Is(err, errOperationWorkerStarted) {
		go func() {
			cmd.Wait() //nolint:errcheck // Reap the detached supervisor; its durable receipt is the authoritative workload result.
		}()
		if err != nil {
			return unknownReceipt(id, receipt, err), errors.Join(ErrOperationUnknown, err)
		}
		return receipt, nil
	}
	receipt.State = OperationFailed
	receipt.Error = err.Error()
	receipt.FinishedAt = time.Now().UTC()
	if persistErr := writeJSON(filepath.Join(dir, "receipt.json"), receipt); persistErr != nil {
		cause := errors.Join(err, persistErr)
		return unknownReceipt(id, receipt, cause), errors.Join(ErrOperationUnknown, cause)
	}
	return receipt, nil
}
