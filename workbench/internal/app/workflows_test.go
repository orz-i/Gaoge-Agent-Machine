package app

import (
	"context"
	"encoding/json"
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

type workflowFake struct {
	WorkflowAPI
	create     func(context.Context, v1.CreateMachine) (v1.Machine, error)
	lifecycle  func(context.Context, string, string) error
	workspaces func(context.Context, string, string) ([]v1.Workspace, error)
	list       func(context.Context, string, string) ([]v1.Entry, error)
	file       func(context.Context, string, string, string) error
	search     func(context.Context, string, v1.SearchFilesRequest) (v1.SearchFilesResponse, error)
	patch      func(context.Context, string, v1.PatchFileRequest) (v1.PatchFileResponse, error)
	upload     func(context.Context, string, string, io.Reader) (int64, error)
	download   func(context.Context, string, string, io.Writer) (int64, error)
	submit     func(context.Context, string, string, v1.OperationRequest) (v1.OperationReceipt, error)
	query      func(context.Context, string, string) (v1.OperationReceipt, error)
	cancel     func(context.Context, string, string) (v1.OperationReceipt, error)
	output     func(context.Context, string, string, string, int64, int) (v1.OutputChunk, error)
	events     func(context.Context, string, string, int64, int64) (OperationEvents, error)
}

func (f *workflowFake) CreateMachine(ctx context.Context, r v1.CreateMachine) (v1.Machine, error) {
	return f.create(ctx, r)
}

func (f *workflowFake) StartMachine(ctx context.Context, id string) error {
	return f.lifecycle(ctx, "start", id)
}

func (f *workflowFake) StopMachine(ctx context.Context, id string) error {
	return f.lifecycle(ctx, "stop", id)
}

func (f *workflowFake) RemoveMachine(ctx context.Context, id string) error {
	return f.lifecycle(ctx, "remove", id)
}

func (f *workflowFake) ListWorkspaces(ctx context.Context) ([]v1.Workspace, error) {
	return f.workspaces(ctx, "list", "")
}

func (f *workflowFake) CreateWorkspace(ctx context.Context) (v1.Workspace, error) {
	r, err := f.workspaces(ctx, "create", "")
	if len(r) == 0 {
		return v1.Workspace{}, err
	}
	return r[0], err
}

func (f *workflowFake) RemoveWorkspace(ctx context.Context, id string) error {
	_, err := f.workspaces(ctx, "remove", id)
	return err
}

func (f *workflowFake) List(ctx context.Context, mid, p string) ([]v1.Entry, error) {
	return f.list(ctx, mid, p)
}

func (f *workflowFake) MkdirAll(ctx context.Context, mid, p string) error {
	return f.file(ctx, "mkdir", mid, p)
}

func (f *workflowFake) RemoveFile(ctx context.Context, mid, p string) error {
	return f.file(ctx, "remove", mid, p)
}

func (f *workflowFake) SearchFiles(ctx context.Context, mid string, r v1.SearchFilesRequest) (v1.SearchFilesResponse, error) {
	return f.search(ctx, mid, r)
}

func (f *workflowFake) PatchFile(ctx context.Context, mid string, r v1.PatchFileRequest) (v1.PatchFileResponse, error) {
	return f.patch(ctx, mid, r)
}

func (f *workflowFake) Upload(ctx context.Context, mid, p string, src io.Reader) (int64, error) {
	return f.upload(ctx, mid, p, src)
}

func (f *workflowFake) Download(ctx context.Context, mid, p string, dst io.Writer) (int64, error) {
	return f.download(ctx, mid, p, dst)
}

func (f *workflowFake) SubmitOperation(ctx context.Context, mid, id string, r v1.OperationRequest) (v1.OperationReceipt, error) {
	return f.submit(ctx, mid, id, r)
}

func (f *workflowFake) QueryOperation(ctx context.Context, mid, id string) (v1.OperationReceipt, error) {
	return f.query(ctx, mid, id)
}

func (f *workflowFake) CancelOperation(ctx context.Context, mid, id string) (v1.OperationReceipt, error) {
	return f.cancel(ctx, mid, id)
}

func (f *workflowFake) ReadOutput(ctx context.Context, mid, id, stream string, offset int64, limit int) (v1.OutputChunk, error) {
	return f.output(ctx, mid, id, stream, offset, limit)
}

func (f *workflowFake) Events(ctx context.Context, mid, id string, stdout, stderr int64) (OperationEvents, error) {
	return f.events(ctx, mid, id, stdout, stderr)
}

type workflowTestAPI struct {
	controllerAPI
	workflows WorkflowAPI
}

func (a *workflowTestAPI) Workflows() WorkflowAPI { return a.workflows }

func workflowController(t *testing.T, fake WorkflowAPI) (*Controller, chan Snapshot) {
	t.Helper()
	states := make(chan Snapshot, 512)
	a := &workflowTestAPI{workflows: fake}
	a.read = func(context.Context) Snapshot {
		return Snapshot{Machines: []Machine{
			{ID: "m-1", Backend: "docker", State: "running", Workspace: "w-1", Terminal: true},
			{ID: "m-2", Backend: "docker", State: "running", Workspace: "w-2", Terminal: true},
			{ID: "local", Backend: "local", State: "running", Workspace: "local"},
		}}
	}
	c := NewController(context.Background(), func(s Snapshot) { states <- s })
	c.interval = time.Hour
	c.factory = func(Profile) (API, error) { return a, nil }
	t.Cleanup(c.Close)
	if err := c.Connect(testProfile(t, "test")); err != nil {
		t.Fatal(err)
	}
	waitSnapshot(t, states, func(s Snapshot) bool { return len(s.Machines) == 3 })
	c.SelectMachine("m-1")
	return c, states
}

func TestMachinePredicatesAcceptFormalDockerBackend(t *testing.T) {
	machine := Machine{ID: "docker-machine", Backend: "docker", State: "running", Terminal: true}
	if !MachineEligible(machine) || !ContainerMachine(machine) {
		t.Fatal("formal docker backend was rejected")
	}
	machine.Terminal = false
	if MachineEligible(machine) {
		t.Fatal("docker machine without terminal capability was accepted")
	}
}

func TestWorkflowLifecycleAndWorkspacesUseExactTargets(t *testing.T) {
	calls := make(chan string, 20)
	machineRelease := make(chan struct{})
	f := &workflowFake{
		create: func(ctx context.Context, r v1.CreateMachine) (v1.Machine, error) {
			if r.Workspace != "w-1" || r.Image != "allowed:image" {
				t.Errorf("create = %+v", r)
			}
			calls <- "create"
			select {
			case <-machineRelease:
				return v1.Machine{ID: "created"}, nil
			case <-ctx.Done():
				return v1.Machine{}, ctx.Err()
			}
		},
		lifecycle: func(ctx context.Context, kind, id string) error {
			calls <- kind + ":" + id
			select {
			case <-machineRelease:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		},
		workspaces: func(_ context.Context, kind, id string) ([]v1.Workspace, error) {
			calls <- kind + ":" + id
			return []v1.Workspace{{ID: "w-1"}, {ID: "local"}}, nil
		},
	}
	c, states := workflowController(t, f)
	for _, kind := range []string{"create", "start", "stop", "remove"} {
		before := controllerSnapshot(t, c)
		if err := c.ManageMachine(MachineCommand{Target: before.Target(), Kind: kind, Create: v1.CreateMachine{Image: "allowed:image", Workspace: "w-1"}}); err != nil {
			t.Fatal(err)
		}
		started := controllerSnapshot(t, c)
		if !started.MachineAction.Busy {
			t.Fatalf("%s did not publish busy state", kind)
		}
		want := kind + ":m-1"
		if kind == "create" {
			want = kind
		}
		if got := await(t, calls); got != want {
			t.Fatalf("call = %q, want %q", got, want)
		}
		machineRelease <- struct{}{}
		waitSnapshot(t, states, func(s Snapshot) bool {
			return s.Revision > started.Revision && !s.MachineAction.Busy && s.MachineAction.Message != ""
		})
	}
	for _, kind := range []string{"list", "create", "remove"} {
		before := controllerSnapshot(t, c)
		id := ""
		if kind == "remove" {
			id = "w-1"
		}
		if err := c.ManageWorkspace(before.ProfileGeneration, kind, id); err != nil {
			t.Fatal(err)
		}
		started := waitSnapshot(t, states, func(s Snapshot) bool {
			return s.Revision > before.Revision && s.Workspaces.Action.Busy
		})
		if got := await(t, calls); got != kind+":"+id {
			t.Fatalf("workspace call = %q", got)
		}
		waitSnapshot(t, states, func(s Snapshot) bool {
			return s.Revision > started.Revision && !s.Workspaces.Action.Busy && s.Workspaces.Action.Message != ""
		})
	}
	s := controllerSnapshot(t, c)
	if err := c.ManageWorkspace(s.ProfileGeneration, "remove", "local"); err == nil {
		t.Fatal("removed local workspace")
	}
	c.SelectMachine("local")
	if err := c.ManageMachine(MachineCommand{Target: controllerSnapshot(t, c).Target(), Kind: "remove"}); err == nil {
		t.Fatal("removed local machine")
	}
	if err := c.ManageMachine(MachineCommand{Target: s.Target(), Kind: "remove"}); err == nil {
		t.Fatal("accepted stale selection")
	}
}

func TestWorkflowFilesTransferSearchPatchAndBounds(t *testing.T) {
	called := make(chan string, 20)
	f := &workflowFake{
		list: func(_ context.Context, mid, p string) ([]v1.Entry, error) {
			called <- "list:" + mid + ":" + p
			entries := make([]v1.Entry, 1001)
			entries[0] = v1.Entry{Name: "source.txt", Size: 8}
			return entries, nil
		},
		file: func(_ context.Context, kind, mid, p string) error { called <- kind + ":" + mid + ":" + p; return nil },
		search: func(_ context.Context, mid string, r v1.SearchFilesRequest) (v1.SearchFilesResponse, error) {
			if mid != "m-1" || r.Path != "src" || r.MaxResults != 100 {
				t.Errorf("search %s %+v", mid, r)
			}
			called <- "search"
			return v1.SearchFilesResponse{Matches: []v1.SearchFileMatch{{Path: "src/a", Text: "fixture-token"}}, Truncated: true}, nil
		},
		patch: func(_ context.Context, mid string, r v1.PatchFileRequest) (v1.PatchFileResponse, error) {
			if mid != "m-1" || r.Path != "src/a" || r.OldText != "old" || r.NewText != "new" {
				t.Errorf("patch %s %+v", mid, r)
			}
			called <- "patch"
			return v1.PatchFileResponse{Replacements: 1, Bytes: 3}, nil
		},
		upload: func(_ context.Context, mid, p string, src io.Reader) (int64, error) {
			b, e := io.ReadAll(src)
			if mid != "m-1" || p != "src/a" || string(b) != "payload" {
				t.Errorf("upload %s %s %q", mid, p, b)
			}
			called <- "upload"
			return int64(len(b)), e
		},
		download: func(_ context.Context, mid, p string, dst io.Writer) (int64, error) {
			called <- "download"
			n, e := io.WriteString(dst, "download")
			return int64(n), e
		},
	}
	c, states := workflowController(t, f)
	before := controllerSnapshot(t, c)
	if err := c.BrowseFiles(before.Target(), `src\nested`); err != nil {
		t.Fatal(err)
	}
	if got := await(t, called); got != "list:m-1:src/nested" {
		t.Fatal(got)
	}
	s := waitSnapshot(t, states, func(s Snapshot) bool { return s.Files.Loaded && !s.Files.Action.Busy })
	if len(s.Files.Entries) != 1000 || !s.Files.ListLimited {
		t.Fatal("unbounded directory display")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	dest := filepath.Join(dir, "dest")
	if err := os.WriteFile(source, []byte("payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, []byte("old destination"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []FileCommand{
		{Kind: "mkdir", Path: "src/new"},
		{Kind: "remove", Path: "src/a"},
		{Kind: "search", Path: "src", Search: v1.SearchFilesRequest{Query: "token"}},
		{Kind: "patch", Path: "src/a", Patch: v1.PatchFileRequest{OldText: "old", NewText: "new"}},
		{Kind: "upload", Path: "src/a", LocalPath: source},
		{Kind: "download", Path: "src/a", LocalPath: dest},
	} {
		before := controllerSnapshot(t, c)
		cmd.Target = before.Target()
		if err := c.OperateFile(cmd); err != nil {
			t.Fatal(err)
		}
		started := waitSnapshot(t, states, func(s Snapshot) bool { return s.Revision > before.Revision && s.Files.Action.Busy })
		await(t, called)
		s = waitSnapshot(t, states, func(s Snapshot) bool { return s.Revision > started.Revision && !s.Files.Action.Busy })
		b, marshalErr := json.Marshal(s)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		if strings.Contains(string(b), "fixture-token") {
			t.Fatal("snapshot leaked credential")
		}
	}
	b, err := os.ReadFile(dest)
	if err != nil || string(b) != "download" {
		t.Fatalf("download %q %v", b, err)
	}
	f.download = func(_ context.Context, _, _ string, w io.Writer) (int64, error) {
		writeFixture(t, w, "partial")
		return 7, errors.New("fixture-token")
	}
	if _, err := downloadFile(context.Background(), f, FileCommand{LocalPath: dest}); err == nil {
		t.Fatal("download failure lost")
	}
	b, err = os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != "download" {
		t.Fatal("failed download replaced destination")
	}
	left, err := filepath.Glob(filepath.Join(dir, ".gam-download-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatal("partial download leaked")
	}
}

func TestWorkflowFilesCancelAndRejectLateSelectionOrProfile(t *testing.T) {
	for _, change := range []string{"cancel", "selection", "profile"} {
		t.Run(change, func(t *testing.T) {
			started, release, returned := make(chan context.Context, 1), make(chan struct{}), make(chan struct{})
			f := &workflowFake{list: func(ctx context.Context, _, _ string) ([]v1.Entry, error) {
				started <- ctx
				<-release
				defer close(returned)
				return []v1.Entry{{Name: "obsolete"}}, nil
			}}
			c, states := workflowController(t, f)
			target := controllerSnapshot(t, c).Target()
			if err := c.BrowseFiles(target, "."); err != nil {
				t.Fatal(err)
			}
			ctx := await(t, started)
			switch change {
			case "cancel":
				c.CancelFiles()
			case "selection":
				c.SelectMachine("m-2")
			case "profile":
				if err := c.Connect(testProfile(t, "replacement")); err != nil {
					t.Fatal(err)
				}
			}
			await(t, ctx.Done())
			close(release)
			await(t, returned)
			if change == "selection" {
				c.SelectMachine("m-1")
			}
			if change != "cancel" {
				if err := c.BrowseFiles(target, "."); err == nil {
					t.Fatal("accepted obsolete target")
				}
			}
			deadline := time.NewTimer(30 * time.Millisecond)
			defer deadline.Stop()
		loop:
			for {
				select {
				case s := <-states:
					if len(s.Files.Entries) > 0 {
						t.Fatal("late file list entered snapshot")
					}
				case <-deadline.C:
					break loop
				}
			}
			if len(controllerSnapshot(t, c).Files.Entries) > 0 {
				t.Fatal("stale result entered current profile")
			}
		})
	}
}

func TestWorkflowTaskUnknownCancelQueryAndNoReplay(t *testing.T) {
	var submits, cancels atomic.Int32
	queryState := atomic.Value{}
	queryState.Store(v1.OperationUnknown)
	cancelStarted, release := make(chan struct{}), make(chan struct{})
	f := &workflowFake{
		submit: func(_ context.Context, mid, id string, r v1.OperationRequest) (v1.OperationReceipt, error) {
			submits.Add(1)
			if mid != "m-1" || !reflect.DeepEqual(r.Commands[0].Args, []string{"program", "a b"}) || r.Commands[0].Dir != "src" {
				t.Errorf("request = %s %+v", mid, r)
			}
			return v1.OperationReceipt{}, errors.New("fixture-token")
		},
		query: func(_ context.Context, _, id string) (v1.OperationReceipt, error) {
			state, ok := queryState.Load().(v1.OperationState)
			if !ok {
				t.Error("invalid fixture query state")
				return v1.OperationReceipt{}, errors.New("invalid fixture state")
			}
			r := v1.OperationReceipt{ID: id, State: state}
			if r.Terminal() {
				n := 23
				r.ExitCode = &n
			}
			return r, nil
		},
		cancel: func(_ context.Context, _, id string) (v1.OperationReceipt, error) {
			cancels.Add(1)
			close(cancelStarted)
			<-release
			return v1.OperationReceipt{ID: id, State: v1.OperationUnknown}, errors.New("lost acknowledgement fixture-token")
		},
	}
	c, states := workflowController(t, f)
	target := controllerSnapshot(t, c).Target()
	id, err := c.SubmitTask(target, `["program","a b"]`, "src")
	if err != nil {
		t.Fatal(err)
	}
	s := waitSnapshot(t, states, func(s Snapshot) bool { return len(s.Tasks) == 1 && !s.Tasks[0].Busy })
	if s.Tasks[0].ID != id || !s.Tasks[0].Unconfirmed || s.Tasks[0].Receipt.State != v1.OperationUnknown {
		t.Fatal("lost submit invented outcome")
	}
	key := s.Tasks[0].Key()
	c.CloseTerminal()
	if err := c.ManageTask(target.Profile, key, "cancel"); err != nil {
		t.Fatal(err)
	}
	cancelling := controllerSnapshot(t, c)
	if !cancelling.Tasks[0].Busy || !cancelling.Tasks[0].CancelPending {
		t.Fatal("cancel did not publish busy state")
	}
	await(t, cancelStarted)
	if task := controllerSnapshot(t, c).Tasks[0]; !task.CancelPending || !task.Busy {
		t.Fatal("missing cancelling state")
	}
	close(release)
	s = waitSnapshot(t, states, func(s Snapshot) bool {
		return s.Revision > cancelling.Revision && len(s.Tasks) == 1 && !s.Tasks[0].Busy && !s.Tasks[0].CancelPending && s.Tasks[0].Unconfirmed && s.Tasks[0].Receipt.State == v1.OperationUnknown
	})
	queryState.Store(v1.OperationFailed)
	beforeQuery := controllerSnapshot(t, c).Revision
	if err := c.ManageTask(target.Profile, key, "query"); err != nil {
		t.Fatal(err)
	}
	s = waitSnapshot(t, states, func(s Snapshot) bool {
		return s.Revision > beforeQuery && len(s.Tasks) == 1 && !s.Tasks[0].Busy && s.Tasks[0].Receipt.Terminal()
	})
	if got := s.Tasks[0]; got.Unconfirmed || got.CancelPending || got.Receipt.ExitCode == nil || *got.Receipt.ExitCode != 23 {
		t.Fatalf("receipt=%+v", got)
	}
	b, marshalErr := json.Marshal(s)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	if strings.Contains(string(b), "fixture-token") {
		t.Fatal("error leaked token")
	}
	if submits.Load() != 1 || cancels.Load() != 1 {
		t.Fatal("automatic replay or cancel")
	}
	if err := c.Connect(testProfile(t, "replacement")); err != nil {
		t.Fatal(err)
	}
	if len(controllerSnapshot(t, c).Tasks) != 0 {
		t.Fatal("task index crossed profile")
	}
	if err := c.ManageTask(target.Profile, key, "query"); err == nil {
		t.Fatal("stale profile task action accepted")
	}
}

type testEvents struct {
	items  []v1.OutputEvent
	closed chan struct{}
	once   sync.Once
	block  bool
}

func (s *testEvents) Next() (v1.OutputEvent, error) {
	if len(s.items) > 0 {
		e := s.items[0]
		s.items = s.items[1:]
		return e, nil
	}
	if s.block {
		<-s.closed
	}
	return v1.OutputEvent{}, io.EOF
}
func (s *testEvents) Close() error { s.once.Do(func() { close(s.closed) }); return nil }

func TestWorkflowTaskSSEReconnectUsesConsumedStdoutStderrOffsets(t *testing.T) {
	var submits, streams atomic.Int32
	cursors := make(chan [2]int64, 4)
	f := &workflowFake{
		submit: func(_ context.Context, _, id string, _ v1.OperationRequest) (v1.OperationReceipt, error) {
			submits.Add(1)
			return v1.OperationReceipt{ID: id, State: v1.OperationAccepted}, nil
		},
		query: func(_ context.Context, _, id string) (v1.OperationReceipt, error) {
			return v1.OperationReceipt{ID: id, State: v1.OperationRunning}, nil
		},
		output: func(_ context.Context, _, _, stream string, offset int64, limit int) (v1.OutputChunk, error) {
			if limit != 32<<10 {
				t.Errorf("unbounded output limit %d", limit)
			}
			data := ""
			if stream == "stdout" {
				switch offset {
				case 0:
					data = "a"
				case 3:
					data = "d"
				}
			} else if offset == 0 {
				data = "x"
			}
			return v1.OutputChunk{Data: []byte(data), NextOffset: offset + int64(len(data))}, nil
		},
		events: func(_ context.Context, _, id string, stdout, stderr int64) (OperationEvents, error) {
			cursors <- [2]int64{stdout, stderr}
			s := &testEvents{closed: make(chan struct{})}
			if streams.Add(1) == 1 {
				s.items = []v1.OutputEvent{{Stream: "stdout", Chunk: &v1.OutputChunk{Data: []byte("bc"), NextOffset: 3}}}
			} else {
				n := 9
				s.items = []v1.OutputEvent{{Receipt: &v1.OperationReceipt{ID: id, State: v1.OperationFailed, ExitCode: &n}}}
			}
			return s, nil
		},
	}
	c, states := workflowController(t, f)
	target := controllerSnapshot(t, c).Target()
	id, err := c.SubmitTask(target, `["program"]`, ".")
	if err != nil {
		t.Fatal(err)
	}
	waitSnapshot(t, states, func(s Snapshot) bool {
		return len(s.Tasks) == 1 && !s.Tasks[0].Busy && s.Tasks[0].Receipt.State == v1.OperationAccepted
	})
	key := "m-1/" + id
	if err := c.ManageTask(target.Profile, key, "output"); err != nil {
		t.Fatal(err)
	}
	if got := await(t, cursors); got != [2]int64{1, 1} {
		t.Fatalf("first cursor=%v", got)
	}
	waitSnapshot(t, states, func(s Snapshot) bool {
		return len(s.Tasks) == 1 && !s.Tasks[0].Streaming && s.Tasks[0].Stdout == "abc" && s.Tasks[0].Unconfirmed
	})
	if err := c.ManageTask(target.Profile, key, "output"); err != nil {
		t.Fatal(err)
	}
	if got := await(t, cursors); got != [2]int64{4, 1} {
		t.Fatalf("resume cursor=%v", got)
	}
	s := waitSnapshot(t, states, func(s Snapshot) bool {
		return len(s.Tasks) == 1 && !s.Tasks[0].Streaming && s.Tasks[0].Receipt.Terminal()
	})
	if task := s.Tasks[0]; task.Stdout != "abcd" || task.Stderr != "x" || task.StdoutOffset != 4 || task.StderrOffset != 1 || *task.Receipt.ExitCode != 9 {
		t.Fatalf("output=%+v", task)
	}
	if submits.Load() != 1 {
		t.Fatal("resume replayed command")
	}
}

func TestWorkflowTaskObservationClosesStreamWithoutCancel(t *testing.T) {
	for _, change := range []string{"stop", "machine", "task", "profile", "disconnect", "close"} {
		t.Run(change, func(t *testing.T) {
			opened := make(chan *testEvents, 1)
			var cancels atomic.Int32
			f := &workflowFake{
				query: func(_ context.Context, _, id string) (v1.OperationReceipt, error) {
					return v1.OperationReceipt{ID: id, State: v1.OperationRunning}, nil
				},
				output: func(_ context.Context, _, _, _ string, offset int64, _ int) (v1.OutputChunk, error) {
					return v1.OutputChunk{NextOffset: offset}, nil
				},
				events: func(context.Context, string, string, int64, int64) (OperationEvents, error) {
					s := &testEvents{closed: make(chan struct{}), block: true}
					opened <- s
					return s, nil
				},
				cancel: func(context.Context, string, string) (v1.OperationReceipt, error) {
					cancels.Add(1)
					return v1.OperationReceipt{}, nil
				},
			}
			c, states := workflowController(t, f)
			target := controllerSnapshot(t, c).Target()
			if err := c.TrackTask(target, "known-task"); err != nil {
				t.Fatal(err)
			}
			waitSnapshot(t, states, func(s Snapshot) bool {
				return len(s.Tasks) == 1 && !s.Tasks[0].Busy && s.Tasks[0].Receipt.State == v1.OperationRunning
			})
			if err := c.ManageTask(target.Profile, "m-1/known-task", "output"); err != nil {
				t.Fatal(err)
			}
			stream := await(t, opened)
			switch change {
			case "stop":
				c.StopTaskOutput()
			case "machine":
				c.SelectMachine("m-2")
			case "task":
				c.SelectTask("")
			case "profile":
				if err := c.Connect(testProfile(t, "replacement")); err != nil {
					t.Fatal(err)
				}
			case "disconnect":
				c.Disconnect()
			case "close":
				c.Close()
			}
			await(t, stream.closed)
			if cancels.Load() != 0 {
				t.Fatal("observation lifecycle cancelled durable operation")
			}
		})
	}
}

func TestWorkflowPathAndCommandValidation(t *testing.T) {
	for _, raw := range []string{"../a", "a/../b", "/etc/passwd", `C:\temp\a`, `\\server\share`, "a\x00b"} {
		if _, err := RemotePath(raw); err == nil {
			t.Errorf("accepted path %q", raw)
		}
	}
	if got, err := JoinRemotePath("目录/a", "b %.txt"); err != nil || got != "目录/a/b %.txt" {
		t.Fatalf("join=%q %v", got, err)
	}
	if _, err := JoinRemotePath("a", "../escape"); err == nil {
		t.Fatal("joined unsafe entry")
	}
	for _, raw := range []string{`null`, `[]`, `["", "a"]`, `["a",null]`, `[1]`, `["a"] true`, `["a","\u0000"]`} {
		if _, err := ParseTaskCommand(raw, "."); err == nil {
			t.Errorf("accepted argv %s", raw)
		}
	}
	if _, err := ParseTaskCommand(`["program"]`, "../outside"); err == nil {
		t.Fatal("accepted cwd traversal")
	}
	task := Task{StdoutOffset: 2}
	if appendOutput(&task, "stdout", v1.OutputChunk{Data: []byte("a"), NextOffset: 99}) || task.StdoutOffset != 2 {
		t.Fatal("advanced unconsumed cursor")
	}
}
