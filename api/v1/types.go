// Package v1 defines the versioned, single-operator Machine service protocol.
package v1

import "github.com/orz-i/Gaoge-Agent-Machine/machine"

const Prefix = "/v1"

type Machine struct {
	ID        string        `json:"id"`
	Backend   string        `json:"backend"`
	State     machine.State `json:"state"`
	Workspace string        `json:"workspace"`
	Image     string        `json:"image,omitempty"`
	Terminal  bool          `json:"terminal"`
	Browser   bool          `json:"browser"`
	Desktop   bool          `json:"desktop"`
}

type Workspace struct {
	ID string `json:"id"`
}

type CreateMachine struct {
	Image       string `json:"image"`
	Workspace   string `json:"workspace"`
	NanoCPUs    int64  `json:"nano_cpus,omitempty"`
	Memory      int64  `json:"memory,omitempty"`
	PidsLimit   int64  `json:"pids_limit,omitempty"`
	NetworkMode string `json:"network_mode,omitempty"`
	TmpfsSize   int64  `json:"tmpfs_size,omitempty"`
	ShmSize     int64  `json:"shm_size,omitempty"`
}

func (c CreateMachine) ContainerConfig() machine.ContainerConfig {
	return machine.ContainerConfig{Image: c.Image, Workspace: c.Workspace, NanoCPUs: c.NanoCPUs, Memory: c.Memory, PidsLimit: c.PidsLimit, NetworkMode: c.NetworkMode, TmpfsSize: c.TmpfsSize, ShmSize: c.ShmSize}
}

type Error struct {
	Code    string                    `json:"code"`
	Message string                    `json:"message"`
	Receipt *machine.OperationReceipt `json:"receipt,omitempty"`
}

type Transfer struct {
	Bytes int64 `json:"bytes"`
}

type OutputEvent struct {
	Stream  string                    `json:"stream"`
	Chunk   *machine.OutputChunk      `json:"chunk,omitempty"`
	Receipt *machine.OperationReceipt `json:"receipt,omitempty"`
	Error   *Error                    `json:"error,omitempty"`
}

// TerminalMessage is a WebSocket JSON frame. The first client frame must be
// start; subsequent frames are input, resize or close. Server frames are
// output, exit or error. Terminal sessions are connection-scoped.
type TerminalMessage struct {
	Type    string                 `json:"type"`
	Command *machine.Command       `json:"command,omitempty"`
	Rows    uint16                 `json:"rows,omitempty"`
	Cols    uint16                 `json:"cols,omitempty"`
	Data    []byte                 `json:"data,omitempty"`
	Result  *machine.ProcessResult `json:"result,omitempty"`
	Error   *Error                 `json:"error,omitempty"`
}
