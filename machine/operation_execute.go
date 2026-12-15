package machine

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// operationWorker owns one token-validated reservation while its inherited
// lock remains held. No receipt is touched until lock adoption is complete.
type operationWorker struct {
	dir     string
	record  operationRecord
	receipt OperationReceipt
}

// runOperationWorker keeps the post-token-check seam private so Windows tests
// can pause a real worker immediately before lock adoption.
func runOperationWorker(root, id string, lock *os.File, beforeAdopt func() error) (err error) {
	if lock == nil {
		return errors.New("worker lock descriptor required")
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	workerToken, ok := os.LookupEnv(OperationWorkerTokenEnv)
	if err = os.Unsetenv(OperationWorkerTokenEnv); err != nil {
		return err
	}
	if !ok || workerToken == "" {
		return errors.New("operation worker reservation token not provided")
	}
	if !validOperationID(id) {
		return ErrInvalidOperationID
	}
	w := operationWorker{dir: filepath.Join(root, operationDirName(id))}
	w.record, err = adoptOperationReservation(root, id, w.dir, workerToken, lock, beforeAdopt)
	if err != nil {
		return err
	}
	if err = w.readAcceptedReceipt(id); err != nil {
		return err
	}
	if err = applyGuestNoNewPrivs(); err != nil {
		return err
	}
	return w.execute()
}

func adoptOperationReservation(root, id, dir, workerToken string, lock *os.File, beforeAdopt func() error) (operationRecord, error) {
	got, err := lock.Stat()
	if err != nil {
		return operationRecord{}, err
	}
	want, err := os.Stat(workerLockFile(root, id))
	if err != nil {
		return operationRecord{}, err
	}
	if !os.SameFile(got, want) {
		return operationRecord{}, errors.New("invalid worker lock")
	}
	// Fence delayed workers before they can hold the shared per-ID lock byte.
	if _, err = readWorkerRecord(dir, workerToken); err != nil {
		return operationRecord{}, err
	}
	if beforeAdopt != nil {
		if err = beforeAdopt(); err != nil {
			return operationRecord{}, err
		}
	}
	if err = adoptWorkerLock(lock); err != nil {
		return operationRecord{}, err
	}
	// The directory can change while waiting for the lock. Revalidate before
	// reading or publishing any receipt, or executing either request.
	return readWorkerRecord(dir, workerToken)
}

func (w *operationWorker) readAcceptedReceipt(id string) error {
	if err := readJSON(filepath.Join(w.dir, "receipt.json"), &w.receipt); err != nil {
		return err
	}
	r, rec := w.receipt, w.record
	if r.State != OperationAccepted || r.ID != id || r.MachineID != rec.MachineID || r.Generation != rec.Generation {
		return errors.New("operation is not an accepted worker reservation")
	}
	return nil
}

func (w *operationWorker) finish(state OperationState, cause error) error {
	w.receipt.State = state
	w.receipt.FinishedAt = time.Now().UTC()
	if cause != nil {
		w.receipt.Error = cause.Error()
	}
	if err := writeJSON(filepath.Join(w.dir, "receipt.json"), w.receipt); err != nil {
		return errors.Join(cause, err)
	}
	return nil
}

func operationCancelled(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "cancel"))
	return err == nil
}

func (w *operationWorker) execute() error {
	if operationCancelled(w.dir) {
		return w.finish(OperationCancelled, nil)
	}
	wsID, err := workspaceIdentity(w.record.Workspace)
	if err != nil || wsID != w.record.WorkspaceID {
		return w.finish(OperationFailed, errors.Join(errors.New("workspace changed before dispatch"), err))
	}
	m, err := OpenLocal(w.record.Workspace)
	if err != nil {
		return w.finish(OperationFailed, err)
	}
	return w.run(m)
}

type operationOutput struct{ stdout, stderr *os.File }

func openOperationOutput(dir string) (*operationOutput, error) {
	stdout, err := os.OpenFile(filepath.Join(dir, "stdout"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	stderr, err := os.OpenFile(filepath.Join(dir, "stderr"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, errors.Join(err, stdout.Close())
	}
	return &operationOutput{stdout: stdout, stderr: stderr}, nil
}

func (out *operationOutput) close() error {
	return errors.Join(out.stdout.Sync(), out.stderr.Sync(), out.stdout.Close(), out.stderr.Close())
}

// run owns the local machine and output handles. Sync and close them before
// publishing a terminal receipt so a completed receipt includes cleanup errors.
func (w *operationWorker) run(m *Local) error {
	output, err := openOperationOutput(w.dir)
	if err != nil {
		return w.finish(OperationFailed, errors.Join(err, m.Close()))
	}
	out := &limitedOperationWriter{w: output.stdout, left: MaxOperationOutput}
	errOut := &limitedOperationWriter{w: output.stderr, left: MaxOperationOutput}
	ctx, stopWatching := watchOperationCancellation(w.dir)
	defer stopWatching()
	if w.record.Request.TimeoutMS > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(w.record.Request.TimeoutMS)*time.Millisecond)
		defer cancel()
	}
	w.receipt.State = OperationRunning
	if err = writeJSON(filepath.Join(w.dir, "receipt.json"), w.receipt); err != nil {
		// A failed running publication cannot authorize a workload or a terminal
		// rewrite. Release resources and leave the outcome unknown.
		return errors.Join(err, output.close(), m.Close())
	}
	result, runErr := w.runCommands(ctx, m, Streams{Stdout: out, Stderr: errOut})
	// Stopping the watcher cancels its context even on success. Capture the
	// deadline outcome first so explicit cancellation retains its own state.
	timedOut := errors.Is(ctx.Err(), context.DeadlineExceeded)
	stopWatching()
	w.receipt.StdoutTruncated = out.truncated
	w.receipt.StderrTruncated = errOut.truncated
	if !result.StartedAt.IsZero() || w.record.Request.ContinueOnError && result.ExitCode != 0 {
		code := result.ExitCode
		w.receipt.ExitCode = &code
		w.receipt.Signal = result.Signal
	}
	cleanupErr := errors.Join(output.close(), m.Close())
	if timedOut {
		return w.finish(OperationFailed, errors.Join(errors.New("operation timed out"), cleanupErr))
	}
	if result.Cancelled {
		return w.finish(OperationCancelled, errors.Join(runErr, cleanupErr))
	}
	if errors.Is(runErr, context.Canceled) {
		return w.finish(OperationCancelled, cleanupErr)
	}
	if runErr != nil || cleanupErr != nil || result.ExitCode != 0 {
		return w.finish(OperationFailed, errors.Join(runErr, cleanupErr))
	}
	return w.finish(OperationSucceeded, nil)
}

func (w *operationWorker) runCommands(ctx context.Context, m *Local, streams Streams) (result ProcessResult, err error) {
	cmds, err := OperationCommands(w.record.Request)
	if err != nil {
		return result, err
	}
	var firstFailure ProcessResult
	var firstErr error
	failed := false
	for i, cmd := range cmds {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		commandStreams := Streams{Stdout: streams.Stdout, Stderr: streams.Stderr}
		if i == 0 {
			commandStreams.Stdin = bytes.NewReader(w.record.Request.Input)
		}
		result, err = w.runCommand(ctx, m, cmd, commandStreams, i, len(cmds))
		if i == 0 {
			w.receipt.StartedAt = result.StartedAt
		}
		if result.Cancelled {
			return result, err
		}
		if ctxErr := ctx.Err(); ctxErr != nil {
			return result, errors.Join(err, ctxErr)
		}
		if err != nil || result.ExitCode != 0 {
			if !w.record.Request.ContinueOnError {
				return result, err
			}
			if !failed {
				firstFailure = failedCommandResult(result)
				failed = true
			}
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	if failed {
		return firstFailure, firstErr
	}
	return result, nil
}

func failedCommandResult(result ProcessResult) ProcessResult {
	if result.ExitCode == 0 {
		result.ExitCode = 1
	}
	return result
}

func (w *operationWorker) runCommand(ctx context.Context, m *Local, cmd Command, streams Streams, index, count int) (ProcessResult, error) {
	if count == 1 && !w.record.Request.ContinueOnError {
		return m.Run(ctx, cmd, streams)
	}
	var stdout, stderr bytes.Buffer
	out := &limitedOperationWriter{w: &stdout, left: MaxCommandResultOutput}
	errOut := &limitedOperationWriter{w: &stderr, left: MaxCommandResultOutput}
	streams.Stdout = io.MultiWriter(streams.Stdout, out)
	streams.Stderr = io.MultiWriter(streams.Stderr, errOut)
	startedAt := time.Now().UTC()
	result, err := m.Run(ctx, cmd, streams)
	commandResult := makeCommandResult(ctx, index, result, err, startedAt, stdout.String(), stderr.String(), out.truncated, errOut.truncated)
	w.receipt.Results = append(w.receipt.Results, commandResult)
	return result, err
}

func makeCommandResult(ctx context.Context, index int, result ProcessResult, err error, startedAt time.Time, stdout, stderr string, stdoutTruncated, stderrTruncated bool) CommandResult {
	commandResult := CommandResult{
		Index: index, State: OperationSucceeded, StartedAt: result.StartedAt, FinishedAt: result.FinishedAt,
		Signal: result.Signal, Stdout: strings.ToValidUTF8(stdout, ""), Stderr: strings.ToValidUTF8(stderr, ""),
		StdoutTruncated: stdoutTruncated, StderrTruncated: stderrTruncated,
	}
	if commandResult.StartedAt.IsZero() {
		commandResult.StartedAt = startedAt
	} else {
		code := result.ExitCode
		commandResult.ExitCode = &code
	}
	if commandResult.FinishedAt.IsZero() {
		commandResult.FinishedAt = time.Now().UTC()
	}
	if err != nil {
		commandResult.Error = err.Error()
	}
	if result.Cancelled || ctx.Err() != nil {
		commandResult.State = OperationCancelled
	} else if err != nil || result.ExitCode != 0 {
		commandResult.State = OperationFailed
	}
	return commandResult
}

// watchOperationCancellation returns an idempotent stop that joins the watcher
// before output is finalized. It also catches cancellation before dispatch.
func watchOperationCancellation(dir string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for {
			if operationCancelled(dir) {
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
	if operationCancelled(dir) {
		cancel()
	}
	return ctx, func() {
		cancel()
		<-done
	}
}
