package v1

import "time"

// TunnelState reports transport observations independently of process liveness.
type TunnelState string

const (
	TunnelConnecting   TunnelState = "connecting"
	TunnelConnected    TunnelState = "connected"
	TunnelDisconnected TunnelState = "disconnected"
	TunnelStopped      TunnelState = "stopped"
)

// LocalAPIStatus describes the connect process's loopback listener.
type LocalAPIStatus struct {
	Listening bool   `json:"listening"`
	Address   string `json:"address,omitempty"` // Literal IP:port, including brackets for IPv6.
}

// ConnectStatus is returned by authenticated GET /v1/management/status in gam connect.
// Persisted copies are historical observations; verify the instance through the
// local API before treating a saved running/connected state as current.
type ConnectStatus struct {
	// Zero identifies a daemon predating canonical durable command batches.
	OperationRevision int            `json:"operation_revision,omitempty"`
	Version           int            `json:"version"`
	InstanceID        string         `json:"instance_id"`
	PID               int            `json:"pid"`
	ProcessRunning    bool           `json:"process_running"`
	LocalAPI          LocalAPIStatus `json:"local_api"`
	TunnelState       TunnelState    `json:"tunnel_state"`
	StartedAt         time.Time      `json:"started_at"`
	UpdatedAt         time.Time      `json:"updated_at"`
}
