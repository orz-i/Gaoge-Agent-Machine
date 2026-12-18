package app

import v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"

// Target is captured when a form or confirmation is opened. Controllers reject
// it after a profile/selection change, including a change away and back.
type Target struct {
	Profile, Selection uint64
	MachineID          string
}

func (s Snapshot) Target() Target {
	return Target{s.ProfileGeneration, s.SelectionGeneration, s.SelectedMachine}
}

type ActionState struct {
	Busy           bool
	Message, Error string
	Details        string // fixed categories/status only, never raw error text
}

type WorkspacesState struct {
	Items  []v1.Workspace
	Loaded bool
	Action ActionState
}

type FilesState struct {
	MachineID, Path string
	Entries         []v1.Entry
	ListLimited     bool
	Loaded          bool
	Search          v1.SearchFilesResponse
	SearchLoaded    bool
	Action          ActionState
}

type Task struct {
	// MachineID is the API route; a local receipt uses its durable workspace identity.
	ID, MachineID                    string
	Receipt                          v1.OperationReceipt
	Busy, Unconfirmed, CancelPending bool
	Streaming, OutputTrimmed         bool
	Stdout, Stderr                   string
	StdoutOffset, StderrOffset       int64
	Message, Error, Details          string
}

func (t Task) Key() string { return t.MachineID + "/" + t.ID }

type MachineCommand struct {
	Target Target
	Kind   string // create, start, stop, remove
	Create v1.CreateMachine
}

type FileCommand struct {
	Target    Target
	Kind      string // mkdir, remove, upload, download, search, patch
	Path      string // relative to the workspace, not the current directory
	LocalPath string
	Search    v1.SearchFilesRequest
	Patch     v1.PatchFileRequest
}

// WorkflowActions are all nonblocking submissions. Errors are local validation
// errors; request outcomes arrive in credential-free snapshots.
type WorkflowActions interface {
	ManageMachine(MachineCommand) error
	ManageWorkspace(profile uint64, kind, id string) error
	BrowseFiles(Target, string) error
	OperateFile(FileCommand) error
	CancelFiles()
	ManageDesktop(DesktopCommand, string) error
	ApplyDesktop(DesktopCommand, DesktopInput) error
	HideDesktop()
	ManageMobile(MobileCommand, string) error
	ApplyMobile(MobileCommand, MobileInput) error
	HideMobile()
	SubmitTask(Target, string, string) (string, error)
	TrackTask(Target, string) error
	SelectTask(string)
	ManageTask(profile uint64, key, kind string) error
	StopTaskOutput()
}

// File/task endpoints exist for local and guest-backed containers. The API has
// no separate files capability; terminal=true is the server's guest marker for
// containers. No capability is inferred for an unknown backend.
func MachineEligible(m Machine) bool {
	return m.State == "running" && (m.Backend == "local" || m.Backend == "android" && m.Terminal ||
		(m.Backend == "docker" || m.Backend == "container" || m.Backend == "wslc") && m.Terminal)
}

func ContainerMachine(m Machine) bool {
	return m.Backend == "docker" || m.Backend == "container" || m.Backend == "wslc"
}
