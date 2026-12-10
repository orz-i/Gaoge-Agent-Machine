// Package management isolates the provisional management/status wire format.
// This is a compatibility reader, not a definition of the backend contract.
package management

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"time"
)

const StatusPath = "/v1/management/status"

var ErrUnsupportedStatus = errors.New("management status schema is unavailable or unsupported")

// Report contains only explicitly reported fields. Missing or future fields
// remain empty. Error contents are intentionally discarded at this boundary:
// a server error can echo an Authorization header or other credentials.
type Report struct {
	Process     string
	LocalAPI    string
	Tunnel      string
	HasError    bool
	LastErrorAt time.Time
}

// Decode accepts additive fields and string or {"state": ...} components.
// The backend schema is still pending. Keep all compatibility changes here;
// never use a successful HTTP response as a substitute for a reported state.
func Decode(reader io.Reader) (Report, error) {
	const maxBody = 1 << 20
	body, err := io.ReadAll(io.LimitReader(reader, maxBody+1))
	if err != nil || len(body) > maxBody {
		return Report{}, ErrUnsupportedStatus
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || len(fields) == 0 {
		return Report{}, ErrUnsupportedStatus
	}
	r := Report{
		Process:  state(fields["process"]),
		LocalAPI: state(fields["local_api"]),
		Tunnel:   state(fields["tunnel"]),
	}
	if r.Process == "" {
		r.Process = state(fields["service"])
	}
	if r.Process == "" && r.LocalAPI == "" && r.Tunnel == "" {
		return Report{}, ErrUnsupportedStatus
	}
	// Preserve occurrence/time, never arbitrary server text.
	if raw := bytes.TrimSpace(fields["last_error"]); len(raw) > 0 && !bytes.Equal(raw, []byte("null")) && !bytes.Equal(raw, []byte(`""`)) {
		r.HasError = true
	}
	_ = json.Unmarshal(fields["last_error_at"], &r.LastErrorAt)
	return r, nil
}

func state(raw json.RawMessage) string {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		var component struct {
			State string `json:"state"`
		}
		if json.Unmarshal(raw, &component) != nil {
			return ""
		}
		value = component.State
	}
	// These are observations, not inferred readiness. New states require an
	// explicit mapping when the backend finalizes the protocol.
	switch value {
	case "unknown", "running", "stopped", "starting", "connected", "disconnected", "connecting", "disabled", "error":
		return value
	default:
		return ""
	}
}
