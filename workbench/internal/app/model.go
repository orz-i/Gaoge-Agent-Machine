package app

import "time"

type State string

const (
	Unknown      State = "unknown"
	Unavailable  State = "unavailable"
	Running      State = "running"
	Stopped      State = "stopped"
	Starting     State = "starting"
	Connected    State = "connected"
	Disconnected State = "disconnected"
	Connecting   State = "connecting"
	Disabled     State = "disabled"
	Failed       State = "error"
)

// Status is presentation data, deliberately separate from the management DTO.
// LocalAPI is never promoted to Connected by a machine-list/HTTP success.
type Status struct {
	Service     State
	LocalAPI    State
	Tunnel      State
	LastError   string
	LastErrorAt time.Time
	CheckedAt   time.Time
}

func InitialStatus() Status {
	return Status{Service: Unknown, LocalAPI: Disconnected, Tunnel: Unknown}
}

type Machine struct {
	ID, Backend, State, Workspace, Image, OS, Arch, Shell string
	Terminal, Browser, Desktop                            bool
}

type TerminalState struct {
	MachineID string
	Opening   bool
	Conn      *TerminalConn
	Error     string
	Outcome   TerminalOutcome
}

// Snapshot contains no Profile or credentials. Each published slice is owned
// by the receiver; revisions let a UI discard out-of-order queued deliveries.
type Snapshot struct {
	Revision            uint64
	Profile             ProfileInfo
	Configured          bool
	Refreshing          bool
	Status              Status
	Machines            []Machine
	MachineError        string
	MachinesAt          time.Time
	SelectedMachine     string
	Terminal            TerminalState
	Desktop             DesktopState
	ProfileGeneration   uint64
	SelectionGeneration uint64
	MachineAction       ActionState
	Workspaces          WorkspacesState
	Files               FilesState
	Tasks               []Task
	SelectedTask        string
}

func InitialSnapshot() Snapshot { return Snapshot{Status: InitialStatus()} }
