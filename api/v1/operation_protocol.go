package v1

// OperationRevisionHeader advertises the authoritative local operation revision
// on every authenticated reverse-tunnel upgrade, including reconnects.
const OperationRevisionHeader = "X-GAM-Operation-Revision"

// OperationProtocol is returned by GET /v1/management/protocol. Unlike public
// health, this endpoint requires the normal management bearer credential.
type OperationProtocol struct {
	OperationRevision int `json:"operation_revision"`
}

func (p *OperationProtocol) UnmarshalJSON(raw []byte) error {
	fields, err := statusFields(raw)
	if err != nil {
		return err
	}
	var rev int
	if len(fields) != 1 || statusField(fields, "operation_revision", &rev, false) != nil || RequireOperationRevision(rev) != nil {
		return ErrOperationRevision
	}
	p.OperationRevision = rev
	return nil
}
