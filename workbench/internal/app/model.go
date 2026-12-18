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
	Service      State
	LocalAPI     State
	Tunnel       State
	PID          int
	StartedAt    time.Time
	UpdatedAt    time.Time
	LocalAddress string
	CurrentError string // Management request only, cleared on success.
	LastError    string
	LastErrorAt  time.Time
	CheckedAt    time.Time
}

func InitialStatus() Status {
	return Status{Service: Unknown, LocalAPI: Disconnected, Tunnel: Unknown}
}

// PollSample records one completed Read, including either partial failure.
type PollSample struct {
	At           time.Time
	Duration     time.Duration
	Service      State
	LocalAPI     State
	Tunnel       State
	MachineCount int
	RunningCount int
	StatusError  string
	MachineError string
}

type MonitorState struct {
	Samples             []PollSample // Up to 30, oldest first, for this session only.
	ConsecutiveFailures int
	LastSuccessAt       time.Time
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
	Discovering         bool
	DiscoveryMessage    string
	RefreshSeconds      int
	Refreshing          bool
	Status              Status
	Monitor             MonitorState
	Machines            []Machine
	MachineError        string
	MachinesAt          time.Time
	SelectedMachine     string
	Terminal            TerminalState
	Desktop             DesktopState
	Mobile              MobileState
	ProfileGeneration   uint64
	SelectionGeneration uint64
	MachineAction       ActionState
	Workspaces          WorkspacesState
	Files               FilesState
	Tasks               []Task
	SelectedTask        string
}

const defaultRefreshSeconds = 5

func InitialSnapshot() Snapshot {
	return Snapshot{Status: InitialStatus(), RefreshSeconds: defaultRefreshSeconds}
}

// ValidRefreshSeconds includes manual-only refresh (0).
func ValidRefreshSeconds(seconds int) bool {
	switch seconds {
	case 0, 2, 5, 10, 30, 60:
		return true
	default:
		return false
	}
}
