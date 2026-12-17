// Package v1 defines the versioned, single-operator Machine service protocol.
// It depends only on the Go standard library so callers across all targets
// (including WASM and external orchestrators) can consume protocol types
// without pulling host runtime dependencies.
package v1

import (
	"errors"
	"time"
)

const Prefix = "/v1"

// State describes the observed lifecycle state of a Machine.
type State string

const (
	Running State = "running"
	Stopped State = "stopped"
)

// Entry describes one directory entry inside a bound workspace.
type Entry struct {
	Name      string `json:"name"`
	Directory bool   `json:"directory"`
	Mode      string `json:"mode"`
	Size      int64  `json:"size"`
}

// SearchFilesRequest selects matching lines in bounded workspace text files.
type SearchFilesRequest struct {
	Query        string `json:"query"`
	Glob         string `json:"glob,omitempty"`
	Path         string `json:"path,omitempty"`
	IgnoreCase   bool   `json:"ignore_case,omitempty"`
	MaxResults   int    `json:"max_results,omitempty"`
	Regex        bool   `json:"regex,omitempty"`
	WholeWord    bool   `json:"whole_word,omitempty"`
	ContextLines int    `json:"context_lines,omitempty"`
}

type SearchFileMatch struct {
	Path   string   `json:"path"`
	Line   int      `json:"line"`
	Text   string   `json:"text"`
	Before []string `json:"before,omitempty"`
	After  []string `json:"after,omitempty"`
}

type SearchFilesResponse struct {
	Matches   []SearchFileMatch `json:"matches"`
	Truncated bool              `json:"truncated"`
}

// PatchFileRequest replaces an exact, unambiguous substring unless ReplaceAll is set.
type PatchFileRequest struct {
	Path          string `json:"path"`
	OldText       string `json:"old_text"`
	NewText       string `json:"new_text"`
	ReplaceAll    bool   `json:"replace_all,omitempty"`
	IfMatchSHA256 string `json:"if_match_sha256,omitempty"`
}

type PatchFileResponse struct {
	Path         string `json:"path"`
	Replacements int    `json:"replacements"`
	Bytes        int64  `json:"bytes"`
	SHA256       string `json:"sha256,omitempty"`
}

// Command is an argument vector, not an implicit shell expression. Dir is
// relative to the bound workspace.
type Command struct {
	Args []string
	Dir  string
}

// ProcessResult reports the observed exit of a completed process.
type ProcessResult struct {
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	ExitCode   int       `json:"exit_code"`
	Signal     string    `json:"signal,omitempty"`
	Cancelled  bool      `json:"cancelled"`
}

// TerminalSize specifies character-cell dimensions for an interactive PTY.
type TerminalSize struct {
	Rows uint16
	Cols uint16
}

// OperationState reports the observed execution phase of a durable Operation.
type OperationState string

const (
	OperationAccepted  OperationState = "accepted"
	OperationRunning   OperationState = "running"
	OperationSucceeded OperationState = "succeeded"
	OperationFailed    OperationState = "failed"
	OperationCancelled OperationState = "cancelled"
	OperationUnknown   OperationState = "unknown"
)

// OperationRequest submits a durable command or sequential batch. Optional
// bounded stdin is passed only to the first command; TimeoutMS bounds the batch.
// ContinueOnError runs subsequent commands after a failure, but never after
// cancellation or timeout.
type OperationRequest struct {
	Command         Command   `json:"command"`
	Commands        []Command `json:"commands,omitempty"`
	TimeoutMS       int       `json:"timeout_ms,omitempty"`
	Input           []byte    `json:"input,omitempty"`
	ContinueOnError bool      `json:"continue_on_error,omitempty"`
}

// OperationCommands validates the command selection and the timeout, returning
// commands in execution order without modifying the caller's request.
func OperationCommands(req OperationRequest) ([]Command, error) {
	if len(req.Command.Args) > 0 && len(req.Commands) > 0 {
		return nil, errors.New("command and commands are mutually exclusive")
	}
	if req.TimeoutMS != 0 && (req.TimeoutMS < 100 || req.TimeoutMS > 600000) {
		return nil, errors.New("timeout_ms must be 0 or between 100 and 600000")
	}
	cmds := req.Commands
	if len(cmds) == 0 {
		cmds = []Command{req.Command}
	}
	if len(cmds) > 16 {
		return nil, errors.New("commands must contain 1..16 commands")
	}
	for _, cmd := range cmds {
		if len(cmd.Args) == 0 || cmd.Args[0] == "" {
			return nil, errors.New("command argv required")
		}
	}
	return cmds, nil
}

// CommandResult records the bounded observed outcome of one command in a batch operation.
type CommandResult struct {
	Index           int            `json:"index"`
	State           OperationState `json:"state"`
	StartedAt       time.Time      `json:"started_at"`
	FinishedAt      time.Time      `json:"finished_at"`
	ExitCode        *int           `json:"exit_code,omitempty"`
	Signal          string         `json:"signal,omitempty"`
	Error           string         `json:"error,omitempty"`
	Stdout          string         `json:"stdout,omitempty"`
	Stderr          string         `json:"stderr,omitempty"`
	StdoutTruncated bool           `json:"stdout_truncated,omitempty"`
	StderrTruncated bool           `json:"stderr_truncated,omitempty"`
}

// OperationReceipt records observed execution facts for one Operation identity.
type OperationReceipt struct {
	ID              string          `json:"id"`
	MachineID       string          `json:"machine_id,omitempty"`
	Generation      string          `json:"generation,omitempty"`
	State           OperationState  `json:"state"`
	AcceptedAt      time.Time       `json:"accepted_at"`
	StartedAt       time.Time       `json:"started_at"`
	FinishedAt      time.Time       `json:"finished_at"`
	ExitCode        *int            `json:"exit_code,omitempty"`
	Signal          string          `json:"signal,omitempty"`
	Error           string          `json:"error,omitempty"`
	StdoutTruncated bool            `json:"stdout_truncated,omitempty"`
	StderrTruncated bool            `json:"stderr_truncated,omitempty"`
	Results         []CommandResult `json:"results,omitempty"`
}

// Terminal reports whether the receipt represents an observed final outcome.
func (r OperationReceipt) Terminal() bool {
	return r.State == OperationSucceeded || r.State == OperationFailed || r.State == OperationCancelled
}

// OutputChunk returns one offset-addressed slice of retained operation output.
type OutputChunk struct {
	Data       []byte `json:"data"`
	NextOffset int64  `json:"next_offset"`
	Complete   bool   `json:"complete"`
}

// ContainerConfig selects finite resource limits on a trusted Linux Engine.
type ContainerConfig struct {
	Image       string
	Workspace   string
	NanoCPUs    int64
	Memory      int64
	PidsLimit   int64
	NetworkMode string
	TmpfsSize   int64
	ShmSize     int64
}

type Machine struct {
	ID           string `json:"id"`
	Name         string `json:"name,omitempty"`
	Backend      string `json:"backend"`
	State        State  `json:"state"`
	Workspace    string `json:"workspace"`
	LocalPath    string `json:"local_path,omitempty"`
	Image        string `json:"image,omitempty"`
	Terminal     bool   `json:"terminal"`
	Browser      bool   `json:"browser"`
	Desktop      bool   `json:"desktop"`
	OS           string `json:"os,omitempty"`
	Arch         string `json:"arch,omitempty"`
	DefaultShell string `json:"defaultShell,omitempty"`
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

func (c CreateMachine) ContainerConfig() ContainerConfig {
	return ContainerConfig(c)
}

type Error struct {
	Code     string            `json:"code"`
	Message  string            `json:"message"`
	Receipt  *OperationReceipt `json:"receipt,omitempty"`
	Delivery string            `json:"delivery,omitempty"`
	Retry    *bool             `json:"retry,omitempty"`
}

type Transfer struct {
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256,omitempty"`
}

type OutputEvent struct {
	Stream  string            `json:"stream"`
	Chunk   *OutputChunk      `json:"chunk,omitempty"`
	Receipt *OperationReceipt `json:"receipt,omitempty"`
	Error   *Error            `json:"error,omitempty"`
}

// TerminalMessage is a WebSocket JSON frame. The first client frame must be
// start; an omitted or empty command selects the backend's interactive shell.
// Subsequent frames are input, resize or close. Server frames are
// output, exit or error. Terminal sessions are connection-scoped.
type TerminalMessage struct {
	Type    string         `json:"type"`
	Command *Command       `json:"command,omitempty"`
	Rows    uint16         `json:"rows,omitempty"`
	Cols    uint16         `json:"cols,omitempty"`
	Data    []byte         `json:"data,omitempty"`
	Result  *ProcessResult `json:"result,omitempty"`
	Error   *Error         `json:"error,omitempty"`
}
