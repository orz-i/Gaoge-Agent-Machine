package machine

import (
	"context"
	"encoding/json"
	"errors"
)

const guestOperationState = "/var/lib/gam/operations"

func (d *Docker) inspectRunningID(ctx context.Context, machineID string) (string, error) {
	c, err := d.inspectOwned(ctx, machineID)
	if err != nil {
		return "", err
	}
	if c.State == nil || c.State.Status != "running" {
		return "", errors.New("machine must be running to access operation state")
	}
	return c.ID, nil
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
	return guestSubmitOperationWith(ctx, d.inspectRunningID, d.runGuest, machineID, id, req)
}

func (d *Docker) QueryOperation(ctx context.Context, machineID, id string) (OperationReceipt, error) {
	return guestQueryOperationWith(ctx, d.inspectRunningID, d.Run, machineID, id)
}

func (d *Docker) CancelOperation(ctx context.Context, machineID, id string) (OperationReceipt, error) {
	return guestCancelOperationWith(ctx, d.inspectRunningID, d.Run, machineID, id)
}

func (d *Docker) ReadOperationOutput(ctx context.Context, machineID, id, stream string, offset int64, limit int) (OutputChunk, error) {
	return guestReadOperationOutputWith(ctx, d.inspectRunningID, d.Run, machineID, id, stream, offset, limit)
}
