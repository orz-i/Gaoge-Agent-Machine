package machine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"
)

const guestOperationState = "/var/lib/gam/operations"

// guestOperation uses the same durable worker as Local. The full container
// ID binds the machine, and the helper resolves the generation inside the
// running guest so a stale Docker inspect cannot mislabel a submission.
// Queries after a restart can recover old receipts from the container layer.
func (d *Docker) guestOperation(ctx context.Context, machineID, action, id string, req *OperationRequest, args ...string) ([]byte, error) {
	if !operationID.MatchString(id) {
		return nil, errors.New("invalid operation ID")
	}
	c, err := d.inspectOwned(ctx, machineID)
	if err != nil {
		return nil, err
	}
	if c.State == nil || c.State.Status != "running" {
		return nil, errors.New("machine must be running to access operation state")
	}
	argv := []string{guestCLI, "operation", action, "--state-dir", guestOperationState, "--workspace", dockerWorkspacePath, "--id", id, "--machine-id", c.ID, "--guest-generation"}
	// Bound the guest cancellation wait to a short control call. The cancel
	// marker remains valid if the caller disconnects before the receipt.
	if action == "cancel" {
		timeout := 5 * time.Second
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < timeout {
			timeout = time.Until(deadline)
		}
		if timeout <= 0 {
			return nil, context.DeadlineExceeded
		}
		argv = append(argv, "--timeout", timeout.String())
	}
	argv = append(argv, args...)
	var out, stderr bytes.Buffer
	streams := Streams{Stdout: &out, Stderr: &stderr}
	if req != nil {
		encoded, err := json.Marshal(req)
		if err != nil {
			return nil, err
		}
		argv = append(argv, "--request-json")
		streams.Stdin = bytes.NewReader(encoded)
	}
	result, err := d.Run(ctx, c.ID, Command{Args: argv}, streams)
	if err != nil {
		return out.Bytes(), err
	}
	if result.ExitCode == nil {
		return out.Bytes(), ErrOutcomeUnknown
	}
	if *result.ExitCode != 0 {
		message := stderr.String()
		if bytes.Contains(stderr.Bytes(), []byte(ErrOperationConflict.Error())) {
			return out.Bytes(), fmt.Errorf("%w: %s", ErrOperationConflict, message)
		}
		return out.Bytes(), fmt.Errorf("guest operation %s exited %d: %s", action, *result.ExitCode, message)
	}
	return out.Bytes(), nil
}

func decodeReceipt(data []byte, err error) (OperationReceipt, error) {
	var r OperationReceipt
	if len(data) > 0 {
		decodeErr := json.Unmarshal(data, &r)
		err = errors.Join(err, decodeErr)
	} else if err == nil {
		err = errors.New("guest returned no operation receipt")
	}
	if err == nil && (r.ID == "" || r.State == "") {
		err = errors.New("guest returned an invalid operation receipt")
	}
	return r, err
}

func (d *Docker) SubmitOperation(ctx context.Context, machineID, id string, req OperationRequest) (OperationReceipt, error) {
	req, err := normalizeOperation(req)
	if err != nil {
		return OperationReceipt{}, err
	}
	data, err := d.guestOperation(ctx, machineID, "submit", id, &req)
	r, err := decodeReceipt(data, err)
	// The caller supplies a stable ID before dispatch, so it can query after
	// losing the control connection without inventing a new operation.
	if err != nil && r.ID == "" && errors.Is(err, ErrOutcomeUnknown) {
		r = unknownReceipt(id, OperationReceipt{}, err)
	}
	return r, err
}

func (d *Docker) QueryOperation(ctx context.Context, machineID, id string) (OperationReceipt, error) {
	data, err := d.guestOperation(ctx, machineID, "query", id, nil)
	return decodeReceipt(data, err)
}

func (d *Docker) CancelOperation(ctx context.Context, machineID, id string) (OperationReceipt, error) {
	data, err := d.guestOperation(ctx, machineID, "cancel", id, nil)
	return decodeReceipt(data, err)
}

func (d *Docker) ReadOperationOutput(ctx context.Context, machineID, id, stream string, offset int64, limit int) (OutputChunk, error) {
	data, err := d.guestOperation(ctx, machineID, "output", id, nil, "--stream", stream, "--offset", strconv.FormatInt(offset, 10), "--limit", strconv.Itoa(limit))
	var chunk OutputChunk
	if err != nil {
		return chunk, err
	}
	err = json.Unmarshal(data, &chunk)
	return chunk, err
}
