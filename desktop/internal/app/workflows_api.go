package app

import (
	"context"
	"io"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
)

// WorkflowAPI is the existing authenticated client contract, with an interface
// for SSE ownership so tests can exercise disconnects without a real transport.
type WorkflowAPI interface {
	CreateMachine(context.Context, v1.CreateMachine) (v1.Machine, error)
	StartMachine(context.Context, string) error
	StopMachine(context.Context, string) error
	RemoveMachine(context.Context, string) error
	ListWorkspaces(context.Context) ([]v1.Workspace, error)
	CreateWorkspace(context.Context) (v1.Workspace, error)
	RemoveWorkspace(context.Context, string) error
	List(context.Context, string, string) ([]v1.Entry, error)
	SearchFiles(context.Context, string, v1.SearchFilesRequest) (v1.SearchFilesResponse, error)
	PatchFile(context.Context, string, v1.PatchFileRequest) (v1.PatchFileResponse, error)
	MkdirAll(context.Context, string, string) error
	RemoveFile(context.Context, string, string) error
	Upload(context.Context, string, string, io.Reader) (int64, error)
	Download(context.Context, string, string, io.Writer) (int64, error)
	SubmitOperation(context.Context, string, string, v1.OperationRequest) (v1.OperationReceipt, error)
	QueryOperation(context.Context, string, string) (v1.OperationReceipt, error)
	CancelOperation(context.Context, string, string) (v1.OperationReceipt, error)
	ReadOutput(context.Context, string, string, string, int64, int) (v1.OutputChunk, error)
	Events(context.Context, string, string, int64, int64) (OperationEvents, error)
}

type OperationEvents interface {
	Next() (v1.OutputEvent, error)
	Close() error
}

type workflowProvider interface{ Workflows() WorkflowAPI }

type clientWorkflows struct{ *client.Client }

func (g *gamAPI) Workflows() WorkflowAPI { return clientWorkflows{g.client} }

func (w clientWorkflows) Events(ctx context.Context, mid, id string, stdout, stderr int64) (OperationEvents, error) {
	return w.Client.Events(ctx, mid, id, stdout, stderr)
}
