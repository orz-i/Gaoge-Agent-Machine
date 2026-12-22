package app

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

type openCall struct {
	ctx        context.Context
	id         string
	cols, rows int
	reply      chan *TerminalConn
}

type controllerAPI struct {
	read   func(context.Context) Snapshot
	open   chan openCall
	closed atomic.Int32
}

func (a *controllerAPI) VerifyAdmission(context.Context) error { return nil }
func (a *controllerAPI) Read(ctx context.Context) Snapshot     { return a.read(ctx) }
func (a *controllerAPI) OpenTerminal(ctx context.Context, id string, cols, rows int) (*TerminalConn, error) {
	call := openCall{ctx: ctx, id: id, cols: cols, rows: rows, reply: make(chan *TerminalConn, 1)}
	a.open <- call
	// Deliberately ignore cancellation until the reply, exercising late success.
	return <-call.reply, nil
}
func (a *controllerAPI) Close() { a.closed.Add(1) }

func machineSnapshot() Snapshot {
	return Snapshot{Machines: []Machine{
		{ID: "m-1", State: "running", Terminal: true},
		{ID: "m-2", State: "running", Terminal: true},
		{ID: "stopped", State: "stopped", Terminal: true},
		{ID: "unsupported", State: "running"},
	}}
}

func testProfile(t *testing.T, name string) Profile {
	t.Helper()
	p, err := NewProfile(name, "http://127.0.0.1:12345", "fixture-token")
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func controllerSnapshot(t *testing.T, c *Controller) Snapshot {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.snapshotLocked()
}

func waitSnapshot(t *testing.T, states <-chan Snapshot, match func(Snapshot) bool) Snapshot {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case s := <-states:
			if match(s) {
				return s
			}
		case <-deadline:
			t.Fatal("timed out waiting for controller snapshot")
			return Snapshot{}
		}
	}
}

func TestControllerTerminalEligibilityAndLifecycle(t *testing.T) {
	for _, action := range []string{"close", "selection", "profile", "disconnect", "dispose", "machine-stopped"} {
		t.Run(action, func(t *testing.T) {
			states := make(chan Snapshot, 128)
			api := &controllerAPI{open: make(chan openCall, 1), read: func(context.Context) Snapshot { return machineSnapshot() }}
			c := NewController(context.Background(), func(s Snapshot) { states <- s })
			c.interval = time.Hour
			c.factory = func(Profile) (API, error) { return api, nil }
			t.Cleanup(c.Close)
			if err := c.Connect(testProfile(t, "first")); err != nil {
				t.Fatal(err)
			}
			waitSnapshot(t, states, func(s Snapshot) bool { return len(s.Machines) > 0 })
			for _, id := range []string{"", "missing", "stopped", "unsupported"} {
				c.SelectMachine(id)
				if err := c.OpenTerminal(80, 24); err == nil {
					t.Fatalf("opened ineligible machine %q", id)
				}
			}
			c.SelectMachine("m-1")
			if err := c.OpenTerminal(91, 31); err != nil {
				t.Fatal(err)
			}
			call := await(t, api.open)
			if call.id != "m-1" || call.cols != 91 || call.rows != 31 {
				t.Fatalf("open call = %+v", call)
			}
			conn := fakeConn(&fakeTerminalStream{})
			call.reply <- conn
			waitSnapshot(t, states, func(s Snapshot) bool { return s.Terminal.Conn == conn })
			if !c.TerminalCurrent(conn) {
				t.Fatal("current terminal rejected")
			}
			switch action {
			case "close":
				c.CloseTerminal()
			case "selection":
				c.SelectMachine("m-2")
			case "profile":
				if err := c.Connect(testProfile(t, "second")); err != nil {
					t.Fatal(err)
				}
			case "disconnect":
				c.Disconnect()
			case "dispose":
				c.Close()
			case "machine-stopped":
				c.mu.Lock()
				sess := c.session
				c.mu.Unlock()
				c.update(sess, func(s *Snapshot) { s.Machines[0].State = "stopped" })
			}
			await(t, call.ctx.Done())
			await(t, conn.Done())
			if c.TerminalCurrent(conn) || controllerSnapshot(t, c).Terminal.Conn != nil {
				t.Fatal("old terminal survived lifecycle change")
			}
			if conn.Outcome().Result != nil {
				t.Fatal("lifecycle change invented process result")
			}
		})
	}
}

func TestControllerRejectsObsoleteTerminalOpen(t *testing.T) {
	for _, action := range []string{"selection", "profile", "disconnect", "dispose", "close-reopen"} {
		t.Run(action, func(t *testing.T) {
			states := make(chan Snapshot, 128)
			api := &controllerAPI{open: make(chan openCall, 2), read: func(context.Context) Snapshot { return machineSnapshot() }}
			c := NewController(context.Background(), func(s Snapshot) { states <- s })
			c.interval = time.Hour
			c.factory = func(Profile) (API, error) { return api, nil }
			t.Cleanup(c.Close)
			if err := c.Connect(testProfile(t, "first")); err != nil {
				t.Fatal(err)
			}
			waitSnapshot(t, states, func(s Snapshot) bool { return len(s.Machines) > 0 })
			c.SelectMachine("m-1")
			if err := c.OpenTerminal(80, 24); err != nil {
				t.Fatal(err)
			}
			old := await(t, api.open)
			switch action {
			case "selection":
				c.SelectMachine("m-2")
			case "profile":
				if err := c.Connect(testProfile(t, "second")); err != nil {
					t.Fatal(err)
				}
			case "disconnect":
				c.Disconnect()
			case "dispose":
				c.Close()
			case "close-reopen":
				c.CloseTerminal()
				if err := c.OpenTerminal(80, 24); err != nil {
					t.Fatal(err)
				}
				newer := await(t, api.open)
				newConn := fakeConn(&fakeTerminalStream{})
				newer.reply <- newConn
				waitSnapshot(t, states, func(s Snapshot) bool { return s.Terminal.Conn == newConn })
			}
			await(t, old.ctx.Done())
			late := fakeConn(&fakeTerminalStream{})
			old.reply <- late
			await(t, late.Done())
			if c.TerminalCurrent(late) || controllerSnapshot(t, c).Terminal.Conn == late {
				t.Fatal("attached obsolete asynchronous open")
			}
		})
	}
}

func TestControllerRejectsObsoletePollAndStopsSession(t *testing.T) {
	states := make(chan Snapshot, 32)
	started, release := make(chan struct{}), make(chan struct{})
	oldAPI := &controllerAPI{read: func(context.Context) Snapshot {
		close(started)
		<-release // simulate a response racing cancellation
		return Snapshot{Machines: []Machine{{ID: "obsolete"}}}
	}}
	newAPI := &controllerAPI{read: func(context.Context) Snapshot { return machineSnapshot() }}
	c := NewController(context.Background(), func(s Snapshot) { states <- s })
	c.interval = time.Hour
	c.factory = func(p Profile) (API, error) {
		if p.Info().Name == "first" {
			return oldAPI, nil
		}
		return newAPI, nil
	}
	defer c.Close()
	if err := c.Connect(testProfile(t, "first")); err != nil {
		t.Fatal(err)
	}
	await(t, started)
	c.mu.Lock()
	oldSession := c.session
	c.mu.Unlock()
	if err := c.Connect(testProfile(t, "second")); err != nil {
		t.Fatal(err)
	}
	latest := waitSnapshot(t, states, func(s Snapshot) bool { return len(s.Machines) == 4 })
	close(release)
	await(t, oldSession.done)
	if got := controllerSnapshot(t, c); got.Revision != latest.Revision || got.Machines[0].ID != "m-1" || oldAPI.closed.Load() != 1 {
		t.Fatalf("stale poll altered current session: %+v", got)
	}
	c.mu.Lock()
	newSession := c.session
	c.mu.Unlock()
	c.Disconnect()
	await(t, newSession.done)
	if newAPI.closed.Load() != 1 || controllerSnapshot(t, c).Configured {
		t.Fatal("disconnect leaked poll session")
	}
}

func TestTransportEOFNeverCreatesProcessResult(t *testing.T) {
	conn := fakeConn(&fakeTerminalStream{next: func() (v1.TerminalMessage, error) { return v1.TerminalMessage{}, io.EOF }})
	defer closeFixture(t, conn)
	if n, err := conn.Read(make([]byte, 1)); n != 0 || !errors.Is(err, io.EOF) {
		t.Fatalf("EOF read = %d, %v", n, err)
	}
	if got := conn.Outcome(); got.Result != nil || !errors.Is(got.Err, io.EOF) {
		t.Fatalf("transport EOF = %+v", got)
	}
}

func TestControllerClosePreservesObservedExitAndPollErrorKeepsPTY(t *testing.T) {
	c := NewController(context.Background(), func(Snapshot) {})
	sess := &session{}
	conn := fakeConn(&fakeTerminalStream{})
	c.session = sess
	c.state = machineSnapshot()
	c.state.SelectedMachine = "m-1"
	c.state.Terminal = TerminalState{MachineID: "m-1", Conn: conn}
	c.update(sess, func(s *Snapshot) {
		s.Machines = nil
		s.MachineError = "temporary polling failure"
	})
	if !c.TerminalCurrent(conn) {
		t.Fatal("polling failure closed a still-connected PTY")
	}
	conn.finish(TerminalOutcome{Result: &v1.ProcessResult{ExitCode: 19}})
	c.CloseTerminal()
	if got := controllerSnapshot(t, c).Terminal; got.Conn != nil || got.Outcome.Result == nil || got.Outcome.Result.ExitCode != 19 || got.Outcome.Closed {
		t.Fatalf("close obscured observed exit: %+v", got)
	}
}

func TestControllerRemovalInvalidatesSelectionAndKeepsSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var fileCtx context.Context
		reading, stopped := make(chan string, 2), make(chan string, 2)
		releaseFiles := make(chan struct{})
		removed := false
		api := &workflowTestAPI{workflows: &workflowFake{
			lifecycle: func(_ context.Context, kind, id string) error {
				if kind != "remove" || id != "m-1" || removed {
					t.Error("unexpected machine operation")
				}
				removed = true
				return nil
			},
			list: func(ctx context.Context, _, _ string) ([]v1.Entry, error) {
				fileCtx = ctx
				<-releaseFiles
				return []v1.Entry{{Name: "obsolete"}}, nil
			},
			query: func(_ context.Context, _, id string) (v1.OperationReceipt, error) {
				return v1.OperationReceipt{ID: id, State: v1.OperationRunning}, nil
			},
			output: func(ctx context.Context, _, _, stream string, _ int64, _ int) (v1.OutputChunk, error) {
				reading <- stream
				<-ctx.Done()
				if ctx.Err() == context.Canceled {
					stopped <- stream
				}
				return v1.OutputChunk{}, ctx.Err()
			},
			cancel: func(context.Context, string, string) (v1.OperationReceipt, error) {
				t.Error("removal cancelled a server task")
				return v1.OperationReceipt{}, nil
			},
		}}
		api.read = func(context.Context) Snapshot {
			if removed {
				return Snapshot{MachinesAt: time.Now()} // successful empty response
			}
			return Snapshot{Machines: []Machine{{ID: "m-1", Backend: "docker", State: "running", Terminal: true}}}
		}
		c := NewController(t.Context(), func(Snapshot) {})
		defer c.Close()
		c.factory = func(Profile) (API, error) { return api, nil }
		if err := c.Connect(testProfile(t, "removal")); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		c.SelectMachine("m-1")
		target := controllerSnapshot(t, c).Target()
		if err := c.TrackTask(target, "known"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if err := c.ManageTask(target.Profile, "m-1/known", "output"); err != nil {
			t.Fatal(err)
		}
		if err := c.BrowseFiles(target, "old"); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		requireTaskOutputPair(t, reading)
		if len(stopped) != 0 {
			t.Fatal("output stopped before machine removal")
		}
		if err := c.ManageMachine(MachineCommand{Target: target, Kind: "remove"}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		s := controllerSnapshot(t, c)
		if s.SelectedMachine != "" || s.SelectionGeneration == target.Selection || s.ProfileGeneration != target.Profile || s.Files.MachineID != "" || s.Files.Action.Busy {
			t.Fatalf("removed machine remained selected: %+v", s.Target())
		}
		requireTaskOutputPair(t, stopped)
		if fileCtx.Err() == nil || len(s.Tasks) != 1 || s.Tasks[0].Key() != "m-1/known" || s.Tasks[0].Streaming || s.Tasks[0].Receipt.State != v1.OperationRunning {
			t.Fatal("removal lost task history or left selection-bound work active")
		}
		if len(s.Monitor.Samples) != 2 || s.MachineAction.Busy || s.MachineAction.Message == "" || s.MachineAction.Error != "" {
			t.Fatal("post-action refresh lost feedback or history")
		}
		c.SelectMachine("m-1") // queued click from the old row
		if controllerSnapshot(t, c).Target() != s.Target() {
			t.Fatal("late click restored a removed machine")
		}
		removed = false // ID reused in a later list
		c.Refresh()
		synctest.Wait()
		c.SelectMachine("m-1")
		close(releaseFiles)
		synctest.Wait()
		if current := controllerSnapshot(t, c); current.SelectedMachine != "m-1" || current.Files.Loaded || c.ManageMachine(MachineCommand{Target: target, Kind: "remove"}) == nil {
			t.Fatal("a late file result or stale confirmation reached the reused ID")
		}
	})
}

func TestControllerSelectionRequiresConfirmedAbsence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		next := machineSnapshot()
		release := make(chan struct{})
		api := &workflowTestAPI{workflows: &workflowFake{lifecycle: func(ctx context.Context, _, _ string) error {
			select {
			case <-release:
			case <-ctx.Done():
			}
			return nil
		}}}
		api.read = func(context.Context) Snapshot { return next }
		api.open = make(chan openCall, 1)
		c := NewController(t.Context(), func(Snapshot) {})
		defer c.Close()
		c.factory = func(Profile) (API, error) { return api, nil }
		if err := c.Connect(testProfile(t, "selection")); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		c.SelectMachine("m-1")
		target := controllerSnapshot(t, c).Target()
		if err := c.OpenTerminal(80, 24); err != nil {
			t.Fatal(err)
		}
		conn := fakeConn(&fakeTerminalStream{})
		await(t, api.open).reply <- conn
		synctest.Wait()
		poll := func(result Snapshot) Snapshot {
			next = result
			c.Refresh()
			synctest.Wait()
			return controllerSnapshot(t, c)
		}
		failed := poll(Snapshot{MachineError: "offline", MachinesAt: time.Now()})
		if failed.Target() != target || !c.TerminalCurrent(conn) || len(failed.Monitor.Samples) != 2 || failed.Monitor.ConsecutiveFailures != 1 {
			t.Fatal("list failure invalidated selection, PTY or history")
		}
		if got := poll(Snapshot{}); got.Target() != target || !c.TerminalCurrent(conn) {
			t.Fatal("absent list was treated as successful empty list")
		}
		stopped := poll(Snapshot{Machines: []Machine{{ID: "m-1", State: "stopped", Backend: "docker"}}})
		if stopped.Target() != target || c.TerminalCurrent(conn) {
			t.Fatal("stopped machine should retain selection and release its PTY")
		}
		if err := c.ManageMachine(MachineCommand{Target: target, Kind: "remove"}); err != nil {
			t.Fatal(err)
		}
		gone := poll(Snapshot{Status: Status{CurrentError: "unavailable"}, Machines: []Machine{{ID: "m-2"}}})
		if gone.SelectedMachine != "" || gone.SelectionGeneration == target.Selection || gone.MachineAction.Busy {
			t.Fatal("successful machine list ignored when management status failed")
		}
		c.SelectMachine("m-2")
		c.SelectMachine("m-1")
		close(release)
		synctest.Wait()
		if got := controllerSnapshot(t, c); got.SelectedMachine != "m-2" || got.MachineAction != (ActionState{}) {
			t.Fatal("stale click or late removal response affected a new selection")
		}
	})
}
