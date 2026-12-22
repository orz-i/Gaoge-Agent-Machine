package app

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

// These fakes never connect to GAM or start workers on the host. The embedded
// interface makes an unexpected endpoint fail immediately instead of succeeding.
type regressionWorkflowAPI struct {
	WorkflowAPI
	workspaceList   func(context.Context) ([]v1.Workspace, error)
	workspaceCreate func(context.Context) (v1.Workspace, error)
	workspaceRemove func(context.Context, string) error
	list            func(context.Context, string, string) ([]v1.Entry, error)
	mkdir           func(context.Context, string, string) error
	remove          func(context.Context, string, string) error
	upload          func(context.Context, string, string, io.Reader) (int64, error)
	download        func(context.Context, string, string, io.Writer) (int64, error)
	search          func(context.Context, string, v1.SearchFilesRequest) (v1.SearchFilesResponse, error)
	patch           func(context.Context, string, v1.PatchFileRequest) (v1.PatchFileResponse, error)
	submit          func(context.Context, string, string, v1.OperationRequest) (v1.OperationReceipt, error)
	query           func(context.Context, string, string) (v1.OperationReceipt, error)
	cancel          func(context.Context, string, string) (v1.OperationReceipt, error)
	output          func(context.Context, string, string, string, int64, int) (v1.OutputChunk, error)
	events          func(context.Context, string, string, int64, int64) (OperationEvents, error)
	createMachine   func(context.Context, v1.CreateMachine) (v1.Machine, error)
	startMachine    func(context.Context, string) error
	stopMachine     func(context.Context, string) error
	removeMachine   func(context.Context, string) error
}

func (f *regressionWorkflowAPI) CreateMachine(ctx context.Context, req v1.CreateMachine) (v1.Machine, error) {
	return f.createMachine(ctx, req)
}

func (f *regressionWorkflowAPI) StartMachine(ctx context.Context, id string) error {
	return f.startMachine(ctx, id)
}

func (f *regressionWorkflowAPI) StopMachine(ctx context.Context, id string) error {
	return f.stopMachine(ctx, id)
}

func (f *regressionWorkflowAPI) RemoveMachine(ctx context.Context, id string) error {
	return f.removeMachine(ctx, id)
}

func (f *regressionWorkflowAPI) ListWorkspaces(ctx context.Context) ([]v1.Workspace, error) {
	return f.workspaceList(ctx)
}

func (f *regressionWorkflowAPI) CreateWorkspace(ctx context.Context) (v1.Workspace, error) {
	return f.workspaceCreate(ctx)
}

func (f *regressionWorkflowAPI) RemoveWorkspace(ctx context.Context, id string) error {
	return f.workspaceRemove(ctx, id)
}

func (f *regressionWorkflowAPI) List(ctx context.Context, mid, name string) ([]v1.Entry, error) {
	return f.list(ctx, mid, name)
}

func (f *regressionWorkflowAPI) MkdirAll(ctx context.Context, mid, name string) error {
	return f.mkdir(ctx, mid, name)
}

func (f *regressionWorkflowAPI) RemoveFile(ctx context.Context, mid, name string) error {
	return f.remove(ctx, mid, name)
}

func (f *regressionWorkflowAPI) Upload(ctx context.Context, mid, name string, src io.Reader) (int64, error) {
	return f.upload(ctx, mid, name, src)
}

func (f *regressionWorkflowAPI) Download(ctx context.Context, mid, name string, dst io.Writer) (int64, error) {
	return f.download(ctx, mid, name, dst)
}

func (f *regressionWorkflowAPI) SearchFiles(ctx context.Context, mid string, req v1.SearchFilesRequest) (v1.SearchFilesResponse, error) {
	return f.search(ctx, mid, req)
}

func (f *regressionWorkflowAPI) PatchFile(ctx context.Context, mid string, req v1.PatchFileRequest) (v1.PatchFileResponse, error) {
	return f.patch(ctx, mid, req)
}

func (f *regressionWorkflowAPI) SubmitOperation(ctx context.Context, mid, id string, req v1.OperationRequest) (v1.OperationReceipt, error) {
	return f.submit(ctx, mid, id, req)
}

func (f *regressionWorkflowAPI) QueryOperation(ctx context.Context, mid, id string) (v1.OperationReceipt, error) {
	return f.query(ctx, mid, id)
}

func (f *regressionWorkflowAPI) CancelOperation(ctx context.Context, mid, id string) (v1.OperationReceipt, error) {
	return f.cancel(ctx, mid, id)
}

func (f *regressionWorkflowAPI) ReadOutput(ctx context.Context, mid, id, stream string, offset int64, limit int) (v1.OutputChunk, error) {
	return f.output(ctx, mid, id, stream, offset, limit)
}

func (f *regressionWorkflowAPI) Events(ctx context.Context, mid, id string, stdout, stderr int64) (OperationEvents, error) {
	return f.events(ctx, mid, id, stdout, stderr)
}

type regressionAppAPI struct{ workflows *regressionWorkflowAPI }

func (f *regressionAppAPI) Workflows() WorkflowAPI                { return f.workflows }
func (f *regressionAppAPI) Close()                                {}
func (f *regressionAppAPI) VerifyAdmission(context.Context) error { return nil }
func (f *regressionAppAPI) Read(context.Context) Snapshot {
	return Snapshot{Machines: []Machine{
		{ID: "local", Backend: "local", State: "running", Workspace: "local", Terminal: true},
		{ID: "container", Backend: "docker", State: "stopped", Workspace: "gam-workspace-test"},
	}}
}

func (f *regressionAppAPI) OpenTerminal(context.Context, string, int, int) (*TerminalConn, error) {
	return nil, errors.New("unexpected terminal open")
}

func regressionController(t *testing.T, api *regressionWorkflowAPI) (*Controller, chan Snapshot) {
	t.Helper()
	states := make(chan Snapshot, 512)
	c := NewController(context.Background(), func(s Snapshot) { states <- s })
	c.factory = func(Profile) (API, error) { return &regressionAppAPI{api}, nil }
	c.interval = time.Hour
	t.Cleanup(c.Close)
	if err := c.Connect(testProfile(t, "workflow-regression")); err != nil {
		t.Fatal(err)
	}
	waitSnapshot(t, states, func(s Snapshot) bool { return len(s.Machines) == 2 })
	c.SelectMachine("local")
	return c, states
}

func TestWorkflowRegressionWorkspaceIntentsAndAsync(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	removed := make(chan string, 1)
	api := &regressionWorkflowAPI{
		workspaceList: func(ctx context.Context) ([]v1.Workspace, error) {
			close(entered)
			select {
			case <-release:
				return []v1.Workspace{{ID: "local"}, {ID: "gam-workspace-test"}}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
		workspaceCreate: func(context.Context) (v1.Workspace, error) { return v1.Workspace{ID: "gam-workspace-created"}, nil },
		workspaceRemove: func(_ context.Context, id string) error { removed <- id; return nil },
	}
	c, states := regressionController(t, api)
	profile := controllerSnapshot(t, c).ProfileGeneration
	if err := c.ManageWorkspace(profile, "list", ""); err != nil {
		t.Fatal(err)
	}
	await(t, entered)
	if !controllerSnapshot(t, c).Workspaces.Action.Busy {
		t.Fatal("list did not publish its pending state before completion")
	}
	close(release)
	waitSnapshot(t, states, func(s Snapshot) bool { return s.Workspaces.Loaded })
	if err := c.ManageWorkspace(profile, "remove", "local"); err == nil {
		t.Fatal("local workspace removal was accepted")
	}
	if err := c.ManageWorkspace(profile, "create", ""); err != nil {
		t.Fatal(err)
	}
	waitSnapshot(t, states, func(s Snapshot) bool {
		return strings.Contains(s.Workspaces.Action.Message, "gam-workspace-created") && !s.Workspaces.Action.Busy
	})
	if err := c.ManageWorkspace(profile, "remove", "gam-workspace-test"); err != nil {
		t.Fatal(err)
	}
	if id := await(t, removed); id != "gam-workspace-test" {
		t.Fatalf("remove targeted %q", id)
	}
	waitSnapshot(t, states, func(s Snapshot) bool {
		return !s.Workspaces.Action.Busy && strings.Contains(s.Workspaces.Action.Message, "已删除")
	})
	c.Disconnect()
	if err := c.ManageWorkspace(profile, "create", ""); err == nil {
		t.Fatal("stale profile action accepted")
	}
}

func TestWorkflowRegressionFilesAndLocalTransfer(t *testing.T) {
	var callsMu sync.Mutex
	var calls []string
	record := func(kind, mid, name string) {
		callsMu.Lock()
		defer callsMu.Unlock()
		calls = append(calls, kind+":"+mid+":"+name)
	}
	api := &regressionWorkflowAPI{
		list: func(_ context.Context, mid, name string) ([]v1.Entry, error) {
			record("list", mid, name)
			return []v1.Entry{{Name: "文 #?%.txt", Size: 4}}, nil
		},
		mkdir:  func(_ context.Context, mid, name string) error { record("mkdir", mid, name); return nil },
		remove: func(_ context.Context, mid, name string) error { record("remove", mid, name); return nil },
		upload: func(_ context.Context, mid, name string, r io.Reader) (int64, error) {
			record("upload", mid, name)
			data, err := io.ReadAll(r)
			if string(data) != "source bytes" {
				t.Errorf("upload body = %q", data)
			}
			return int64(len(data)), err
		},
		download: func(_ context.Context, mid, name string, w io.Writer) (int64, error) {
			record("download", mid, name)
			n, err := io.WriteString(w, "observed download")
			return int64(n), err
		},
		search: func(_ context.Context, mid string, req v1.SearchFilesRequest) (v1.SearchFilesResponse, error) {
			record("search", mid, req.Path)
			if req.Query != "needle" || !req.IgnoreCase || req.MaxResults <= 0 {
				t.Errorf("search request = %+v", req)
			}
			return v1.SearchFilesResponse{Matches: []v1.SearchFileMatch{{Path: "docs/文 #?%.txt", Line: 2, Text: "needle"}}}, nil
		},
		patch: func(_ context.Context, mid string, req v1.PatchFileRequest) (v1.PatchFileResponse, error) {
			record("patch", mid, req.Path)
			if req.OldText != "needle" || req.NewText != "replacement" || !req.ReplaceAll {
				t.Errorf("patch request = %+v", req)
			}
			return v1.PatchFileResponse{Path: req.Path, Replacements: 2, Bytes: 24}, nil
		},
	}
	c, states := regressionController(t, api)
	target := controllerSnapshot(t, c).Target()
	if err := c.BrowseFiles(target, "docs/./"); err != nil {
		t.Fatal(err)
	}
	waitSnapshot(t, states, func(s Snapshot) bool { return s.Files.Loaded && !s.Files.Action.Busy })
	localDir := t.TempDir()
	source, dest := filepath.Join(localDir, "source.txt"), filepath.Join(localDir, "destination.txt")
	if err := os.WriteFile(source, []byte("source bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []FileCommand{
		{Kind: "mkdir", Path: "docs/new"},
		{Kind: "upload", Path: "docs/文 #?%.txt", LocalPath: source},
		{Kind: "download", Path: "docs/文 #?%.txt", LocalPath: dest},
		{Kind: "search", Path: "docs", Search: v1.SearchFilesRequest{Query: "needle", IgnoreCase: true}},
		{Kind: "patch", Path: "docs/文 #?%.txt", Patch: v1.PatchFileRequest{OldText: "needle", NewText: "replacement", ReplaceAll: true}},
		{Kind: "remove", Path: "docs/文 #?%.txt"},
	} {
		before := controllerSnapshot(t, c).Revision
		cmd.Target = target
		if err := c.OperateFile(cmd); err != nil {
			t.Fatalf("%s: %v", cmd.Kind, err)
		}
		started := waitSnapshot(t, states, func(s Snapshot) bool { return s.Revision > before && s.Files.Action.Busy })
		s := waitSnapshot(t, states, func(s Snapshot) bool {
			return s.Revision > started.Revision && !s.Files.Action.Busy && s.Files.Action.Message != "目录已更新"
		})
		if s.Files.Action.Error != "" {
			t.Fatalf("%s: %+v", cmd.Kind, s.Files.Action)
		}
	}
	data, err := os.ReadFile(dest)
	if err != nil || string(data) != "observed download" {
		t.Fatalf("download = %q, %v", data, err)
	}
	callsMu.Lock()
	defer callsMu.Unlock()
	if len(calls) != 7 || calls[0] != "list:local:docs" || calls[2] != "upload:local:docs/文 #?%.txt" {
		t.Fatalf("file calls = %q", calls)
	}
	for _, name := range []string{"../escape", "/absolute", `C:\secret`, "."} {
		if err := c.OperateFile(FileCommand{Target: target, Kind: "remove", Path: name}); err == nil {
			t.Fatalf("unsafe removal path accepted: %q", name)
		}
	}
}

func TestWorkflowRegressionSelectionCancelsReadAndFencesLateResult(t *testing.T) {
	started, release, done := make(chan context.Context, 1), make(chan struct{}), make(chan struct{})
	api := &regressionWorkflowAPI{list: func(ctx context.Context, _, _ string) ([]v1.Entry, error) {
		started <- ctx
		<-release // emulate a transport racing context cancellation
		close(done)
		return []v1.Entry{{Name: "obsolete"}}, nil
	}}
	c, _ := regressionController(t, api)
	target := controllerSnapshot(t, c).Target()
	if err := c.BrowseFiles(target, "."); err != nil {
		t.Fatal(err)
	}
	readCtx := await(t, started)
	c.SelectMachine("container")
	await(t, readCtx.Done())
	close(release)
	await(t, done)
	if err := c.BrowseFiles(target, "."); err == nil {
		t.Fatal("obsolete selection accepted")
	}
	if s := controllerSnapshot(t, c); s.Files.MachineID != "container" || len(s.Files.Entries) != 0 {
		t.Fatalf("old response contaminated new selection: %+v", s.Files)
	}
}

type regressionEvents struct {
	items  []v1.OutputEvent
	block  <-chan struct{}
	closed chan struct{}
	once   sync.Once
}

func (s *regressionEvents) Next() (v1.OutputEvent, error) {
	if len(s.items) > 0 {
		e := s.items[0]
		s.items = s.items[1:]
		return e, nil
	}
	if s.block != nil {
		select {
		case <-s.block:
		case <-s.closed:
		}
	}
	return v1.OutputEvent{}, io.EOF
}

func (s *regressionEvents) Close() error {
	s.once.Do(func() {
		if s.closed != nil {
			close(s.closed)
		}
	})
	return nil
}

func TestWorkflowRegressionUnknownSubmitAndOffsetResumeNeverReplay(t *testing.T) {
	var submits, queries, cancellations atomic.Int32
	offsets := make(chan [2]int64, 3)
	var streamNumber atomic.Int32
	api := &regressionWorkflowAPI{}
	api.submit = func(_ context.Context, mid, id string, req v1.OperationRequest) (v1.OperationReceipt, error) {
		submits.Add(1)
		if mid != "local" || !strings.HasPrefix(id, "workbench-") || !reflect.DeepEqual(req.Commands[0].Args, []string{"program", "one two", "#?%"}) || req.Commands[0].Dir != "docs" {
			t.Errorf("submit = %s / %s / %+v", mid, id, req)
		}
		return v1.OperationReceipt{}, io.ErrUnexpectedEOF
	}
	api.query = func(_ context.Context, mid, id string) (v1.OperationReceipt, error) {
		queries.Add(1)
		return v1.OperationReceipt{ID: id, MachineID: mid, State: v1.OperationRunning}, nil
	}
	api.cancel = func(_ context.Context, mid, id string) (v1.OperationReceipt, error) {
		cancellations.Add(1)
		return v1.OperationReceipt{ID: id, MachineID: mid, State: v1.OperationCancelled}, nil
	}
	api.output = func(_ context.Context, _, _, _ string, offset int64, _ int) (v1.OutputChunk, error) {
		return v1.OutputChunk{NextOffset: offset}, nil
	}
	api.events = func(_ context.Context, mid, id string, stdout, stderr int64) (OperationEvents, error) {
		offsets <- [2]int64{stdout, stderr}
		if streamNumber.Add(1) == 1 {
			return &regressionEvents{items: []v1.OutputEvent{
				{Stream: "stdout", Chunk: &v1.OutputChunk{Data: []byte("a😀"), NextOffset: 5}},
				{Stream: "stderr", Chunk: &v1.OutputChunk{Data: []byte("err"), NextOffset: 3}},
			}}, nil
		}
		code := 17
		return &regressionEvents{items: []v1.OutputEvent{
			{Stream: "stdout", Chunk: &v1.OutputChunk{Data: []byte("!"), NextOffset: 6}},
			{Receipt: &v1.OperationReceipt{ID: id, MachineID: mid, State: v1.OperationFailed, ExitCode: &code}},
		}}, nil
	}
	c, states := regressionController(t, api)
	target := controllerSnapshot(t, c).Target()
	id, err := c.SubmitTask(target, `["program","one two","#?%"]`, "docs")
	if err != nil {
		t.Fatal(err)
	}
	s := waitSnapshot(t, states, func(s Snapshot) bool { return len(s.Tasks) == 1 && !s.Tasks[0].Busy })
	if !s.Tasks[0].Unconfirmed || s.Tasks[0].ID != id || submits.Load() != 1 {
		t.Fatalf("uncertain submit = %+v", s.Tasks)
	}
	key := s.Tasks[0].Key()
	if err := c.ManageTask(target.Profile, key, "output"); err != nil {
		t.Fatal(err)
	}
	if got := await(t, offsets); got != [2]int64{} {
		t.Fatalf("first offsets = %v", got)
	}
	waitSnapshot(t, states, func(s Snapshot) bool { return !s.Tasks[0].Streaming && s.Tasks[0].StdoutOffset == 5 })
	if err := c.ManageTask(target.Profile, key, "output"); err != nil {
		t.Fatal(err)
	}
	if got := await(t, offsets); got != [2]int64{5, 3} {
		t.Fatalf("resumed offsets = %v", got)
	}
	s = waitSnapshot(t, states, func(s Snapshot) bool { return s.Tasks[0].Receipt.Terminal() && !s.Tasks[0].Streaming })
	task := s.Tasks[0]
	if task.Stdout != "a😀!" || task.Stderr != "err" || task.StdoutOffset != 6 || task.StderrOffset != 3 || task.Receipt.ExitCode == nil || *task.Receipt.ExitCode != 17 {
		t.Fatalf("resumed task = %+v", task)
	}
	c.CloseTerminal()
	c.Close()
	if submits.Load() != 1 || cancellations.Load() != 0 || queries.Load() != 2 {
		t.Fatalf("submit/query/cancel = %d/%d/%d", submits.Load(), queries.Load(), cancellations.Load())
	}
}

func TestWorkflowRegressionWindowStopsReaderWithoutCancellingTask(t *testing.T) {
	var cancellations atomic.Int32
	opened := make(chan *regressionEvents, 1)
	api := &regressionWorkflowAPI{}
	api.submit = func(_ context.Context, mid, id string, _ v1.OperationRequest) (v1.OperationReceipt, error) {
		return v1.OperationReceipt{ID: id, MachineID: mid, State: v1.OperationAccepted}, nil
	}
	api.query = func(_ context.Context, mid, id string) (v1.OperationReceipt, error) {
		return v1.OperationReceipt{ID: id, MachineID: mid, State: v1.OperationRunning}, nil
	}
	api.output = func(_ context.Context, _, _, _ string, offset int64, _ int) (v1.OutputChunk, error) {
		return v1.OutputChunk{NextOffset: offset}, nil
	}
	api.cancel = func(context.Context, string, string) (v1.OperationReceipt, error) {
		cancellations.Add(1)
		return v1.OperationReceipt{}, nil
	}
	api.events = func(context.Context, string, string, int64, int64) (OperationEvents, error) {
		stream := &regressionEvents{block: make(chan struct{}), closed: make(chan struct{})}
		opened <- stream
		return stream, nil
	}
	c, states := regressionController(t, api)
	target := controllerSnapshot(t, c).Target()
	if _, err := c.SubmitTask(target, `["program"]`, "."); err != nil {
		t.Fatal(err)
	}
	s := waitSnapshot(t, states, func(s Snapshot) bool { return len(s.Tasks) == 1 && !s.Tasks[0].Busy })
	if err := c.ManageTask(target.Profile, s.Tasks[0].Key(), "output"); err != nil {
		t.Fatal(err)
	}
	stream := await(t, opened)
	c.Close()
	await(t, stream.closed)
	if cancellations.Load() != 0 {
		t.Fatal("closing the window cancelled a durable worker")
	}
}

func TestWorkflowRegressionMachineLifecycleRetainsWorkspace(t *testing.T) {
	called := make(chan string, 4)
	api := &regressionWorkflowAPI{
		createMachine: func(_ context.Context, req v1.CreateMachine) (v1.Machine, error) {
			if req.Image != "allowed:latest" || req.Workspace != "gam-workspace-test" || req.Memory != 268435456 {
				t.Errorf("machine config = %+v", req)
			}
			called <- "create"
			return v1.Machine{ID: "new-container", State: v1.Stopped}, nil
		},
		startMachine:    func(_ context.Context, id string) error { called <- "start:" + id; return nil },
		stopMachine:     func(_ context.Context, id string) error { called <- "stop:" + id; return nil },
		removeMachine:   func(_ context.Context, id string) error { called <- "remove:" + id; return nil },
		workspaceRemove: func(context.Context, string) error { t.Error("lifecycle removed workspace data"); return nil },
	}
	c, states := regressionController(t, api)
	c.SelectMachine("container")
	target := controllerSnapshot(t, c).Target()
	for _, kind := range []string{"create", "start", "stop", "remove"} {
		before := controllerSnapshot(t, c).Revision
		cmd := MachineCommand{Target: target, Kind: kind, Create: v1.CreateMachine{Image: "allowed:latest", Workspace: "gam-workspace-test", Memory: 268435456}}
		if err := c.ManageMachine(cmd); err != nil {
			t.Fatal(err)
		}
		started := waitSnapshot(t, states, func(s Snapshot) bool {
			return s.Revision > before && s.MachineAction.Busy
		})
		got := await(t, called)
		if got != kind && got != kind+":container" {
			t.Fatalf("lifecycle dispatch = %q", got)
		}
		waitSnapshot(t, states, func(s Snapshot) bool {
			return s.Revision > started.Revision && !s.MachineAction.Busy && s.MachineAction.Message != ""
		})
	}
	c.SelectMachine("local")
	if err := c.ManageMachine(MachineCommand{Target: controllerSnapshot(t, c).Target(), Kind: "remove"}); err == nil {
		t.Fatal("local lifecycle mutation accepted")
	}
	if err := c.ManageMachine(MachineCommand{Target: target, Kind: "create", Create: v1.CreateMachine{Image: "allowed:latest", Workspace: "gam-workspace-test"}}); err == nil {
		t.Fatal("stale create form accepted")
	}
}

func TestWorkflowRegressionCancelRequiresObservedOutcome(t *testing.T) {
	var submits, cancels, queries atomic.Int32
	api := &regressionWorkflowAPI{
		submit: func(_ context.Context, mid, id string, _ v1.OperationRequest) (v1.OperationReceipt, error) {
			submits.Add(1)
			return v1.OperationReceipt{ID: id, MachineID: mid, State: v1.OperationAccepted}, nil
		},
		cancel: func(_ context.Context, mid, id string) (v1.OperationReceipt, error) {
			cancels.Add(1)
			return v1.OperationReceipt{ID: id, MachineID: mid, State: v1.OperationRunning}, nil
		},
		query: func(_ context.Context, mid, id string) (v1.OperationReceipt, error) {
			switch queries.Add(1) {
			case 1:
				return v1.OperationReceipt{ID: id, MachineID: mid, State: v1.OperationRunning}, nil
			case 2:
				return v1.OperationReceipt{}, errors.New("query acknowledgement lost")
			default:
				return v1.OperationReceipt{ID: id, MachineID: mid, State: v1.OperationCancelled}, nil
			}
		},
	}
	c, states := regressionController(t, api)
	target := controllerSnapshot(t, c).Target()
	if _, err := c.SubmitTask(target, `["program"]`, "."); err != nil {
		t.Fatal(err)
	}
	s := waitSnapshot(t, states, func(s Snapshot) bool { return len(s.Tasks) == 1 && !s.Tasks[0].Busy })
	key := s.Tasks[0].Key()
	if err := c.ManageTask(target.Profile, key, "cancel"); err != nil {
		t.Fatal(err)
	}
	s = waitSnapshot(t, states, func(s Snapshot) bool { return !s.Tasks[0].Busy && s.Tasks[0].Receipt.State == v1.OperationRunning })
	if s.Tasks[0].Receipt.Terminal() || !s.Tasks[0].CancelPending {
		t.Fatal("cancel acknowledgement must remain pending until an observed terminal receipt")
	}
	for _, uncertain := range []bool{false, true} {
		before := controllerSnapshot(t, c).Revision
		if err := c.ManageTask(target.Profile, key, "query"); err != nil {
			t.Fatal(err)
		}
		s = waitSnapshot(t, states, func(s Snapshot) bool { return s.Revision > before && !s.Tasks[0].Busy })
		task := s.Tasks[0]
		if !task.CancelPending || task.Receipt.Terminal() || task.Unconfirmed != uncertain {
			t.Fatalf("query cleared acknowledged cancellation or invented an outcome: %+v", task)
		}
	}
	if err := c.ManageTask(target.Profile, key, "query"); err != nil {
		t.Fatal(err)
	}
	final := waitSnapshot(t, states, func(s Snapshot) bool { return s.Tasks[0].Receipt.State == v1.OperationCancelled && !s.Tasks[0].Busy })
	if final.Tasks[0].CancelPending || final.Tasks[0].Unconfirmed {
		t.Fatal("observed cancellation did not clear pending state")
	}
	if submits.Load() != 1 || cancels.Load() != 1 {
		t.Fatalf("submit/cancel = %d/%d", submits.Load(), cancels.Load())
	}
}
