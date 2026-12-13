package machine

import "context"

func (w *WSLC) SubmitOperation(ctx context.Context, machineID, id string, req OperationRequest) (OperationReceipt, error) {
	return guestSubmitOperationWith(ctx, w.inspectRunningID, w.runGuest, machineID, id, req)
}

func (w *WSLC) QueryOperation(ctx context.Context, machineID, id string) (OperationReceipt, error) {
	return guestQueryOperationWith(ctx, w.inspectRunningID, w.Run, machineID, id)
}

func (w *WSLC) CancelOperation(ctx context.Context, machineID, id string) (OperationReceipt, error) {
	return guestCancelOperationWith(ctx, w.inspectRunningID, w.Run, machineID, id)
}

func (w *WSLC) ReadOperationOutput(ctx context.Context, machineID, id, stream string, offset int64, limit int) (OutputChunk, error) {
	return guestReadOperationOutputWith(ctx, w.inspectRunningID, w.Run, machineID, id, stream, offset, limit)
}
