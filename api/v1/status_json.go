package v1

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
)

// ErrOperationRevision means that no operator session may be established.
var ErrOperationRevision = errors.New("incompatible GAM operation protocol: revision 2 required")

// RequireOperationRevision rejects missing, old and unknown operation contracts.
func RequireOperationRevision(revision int) error {
	if revision != OperationWireRevision {
		return ErrOperationRevision
	}
	return nil
}

var errStatusWire = errors.New("invalid management status")

// statusFields retains exact, unambiguous field names. Unknown additive fields
// remain readable, but cannot replace a required field through case-folding.
func statusFields(raw []byte) (map[string]json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	tk, err := d.Token()
	if err != nil || tk != json.Delim('{') {
		return nil, errStatusWire
	}
	fields := make(map[string]json.RawMessage)
	for d.More() {
		tk, err = d.Token()
		k, ok := tk.(string)
		if err != nil || !ok || fields[k] != nil {
			return nil, errStatusWire
		}
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return nil, errStatusWire
		}
		fields[k] = value
	}
	if _, err = d.Token(); err != nil {
		return nil, errStatusWire
	}
	return fields, nil
}

func statusField(fields map[string]json.RawMessage, name string, dst any, optional bool) error {
	for k := range fields {
		if k != name && strings.EqualFold(k, name) {
			return errStatusWire
		}
	}
	raw, ok := fields[name]
	if optional && !ok {
		return nil
	}
	if !ok || bytes.Equal(raw, []byte("null")) || json.Unmarshal(raw, dst) != nil {
		return errStatusWire
	}
	return nil
}

// UnmarshalJSON shares the same admission contract for private disk snapshots
// and authenticated live responses. Neither path supplies implicit defaults.
func (s *ConnectStatus) UnmarshalJSON(raw []byte) error {
	f, err := statusFields(raw)
	if err != nil {
		return err
	}
	var status ConnectStatus
	if statusField(f, "operation_revision", &status.OperationRevision, false) != nil || RequireOperationRevision(status.OperationRevision) != nil {
		return ErrOperationRevision
	}
	for name, dst := range map[string]any{
		"version": &status.Version, "instance_id": &status.InstanceID, "pid": &status.PID,
		"process_running": &status.ProcessRunning, "local_api": &status.LocalAPI, "tunnel_state": &status.TunnelState,
		"started_at": &status.StartedAt, "updated_at": &status.UpdatedAt,
	} {
		if err := statusField(f, name, dst, false); err != nil {
			return err
		}
	}
	*s = status
	return nil
}

func (s *LocalAPIStatus) UnmarshalJSON(raw []byte) error {
	f, err := statusFields(raw)
	if err != nil {
		return err
	}
	var local LocalAPIStatus
	if err := statusField(f, "listening", &local.Listening, false); err != nil {
		return err
	}
	if err := statusField(f, "address", &local.Address, true); err != nil {
		return err
	}
	*s = local
	return nil
}
