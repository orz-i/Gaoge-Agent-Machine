package app

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

func TestControllerMonitorPartialFailureAndRecovery(t *testing.T) {
	var statusCalls, machineCalls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Error("unexpected write")
		}
		switch r.URL.Path {
		case "/v1/management/status":
			call := statusCalls.Add(1)
			switch call {
			case 1, 2, 4, 6: // admission, then successful polls 1, 3 and 5
				now := time.Now()
				encodeFixture(t, w, v1.ConnectStatus{
					OperationRevision: v1.OperationWireRevision, Version: 1, InstanceID: "instance", PID: 42, StartedAt: now, UpdatedAt: now,
					// Admit a live service; later polls may truthfully report a stopped one.
					ProcessRunning: call == 1,
					LocalAPI:       v1.LocalAPIStatus{Listening: call == 1, Address: r.Host},
					TunnelState:    v1.TunnelStopped,
				})
				return
			}
		case "/v1/machines":
			switch machineCalls.Add(1) {
			case 1, 2, 5:
				writeFixture(t, w, `[{"state":"running"},{"state":"stopped"}]`)
				return
			}
		default:
			t.Error("unexpected endpoint")
		}
		w.WriteHeader(http.StatusForbidden)
		writeFixture(t, w, `{"code":"forbidden","message":"private-detail fixture-token"}`)
	}))
	defer server.Close()
	profile, err := NewProfile("monitor", server.URL, "fixture-token")
	if err != nil {
		t.Fatal(err)
	}
	states := make(chan Snapshot, 16)
	c := NewController(t.Context(), func(s Snapshot) { states <- s })
	defer c.Close()
	if err := c.SetRefreshSeconds(0); err != nil {
		t.Fatal(err)
	}
	if err := c.Connect(profile); err != nil {
		t.Fatal(err)
	}
	var lastSuccess time.Time
	var lastFailure Status
	for i, want := range []struct {
		statusErr, machineErr bool
		failures              int
	}{
		{false, false, 0}, {true, false, 1}, {false, true, 2}, {true, true, 3}, {false, false, 0},
	} {
		if i > 0 {
			c.Refresh()
		}
		s := waitSnapshot(t, states, func(s Snapshot) bool { return len(s.Monitor.Samples) == i+1 })
		sample := s.Monitor.Samples[i]
		if sample.At.IsZero() || sample.Duration < 0 || sample.Service != s.Status.Service || sample.Tunnel != s.Status.Tunnel || sample.LocalAPI != s.Status.LocalAPI {
			t.Fatalf("read %d missing timing or state: %+v", i, sample)
		}
		if (sample.StatusError != "") != want.statusErr || (sample.MachineError != "") != want.machineErr || sample.StatusError != s.Status.CurrentError || sample.MachineError != s.MachineError {
			t.Fatalf("read %d mixed up endpoint errors: %+v", i, sample)
		}
		if !want.machineErr && (sample.MachineCount != 2 || sample.RunningCount != 1) || want.machineErr && (sample.MachineCount != 0 || sample.RunningCount != 0) {
			t.Fatalf("read %d incorrect machine counts: %+v", i, sample)
		}
		if want.failures == 0 {
			lastSuccess = sample.At
			if s.Status.LastError != lastFailure.LastError || !s.Status.LastErrorAt.Equal(lastFailure.LastErrorAt) {
				t.Fatal("successful read changed historical error")
			}
		} else {
			lastFailure = s.Status
		}
		if s.Monitor.ConsecutiveFailures != want.failures || !s.Monitor.LastSuccessAt.Equal(lastSuccess) {
			t.Fatalf("read %d wrong failure or recovery metrics: %+v", i, s.Monitor)
		}
		if text := fmt.Sprint(s); strings.Contains(text, "private-detail") || strings.Contains(text, "fixture-token") {
			t.Fatal("sensitive response escaped into monitor")
		}
	}
	if statusCalls.Load() != 6 || machineCalls.Load() != 5 {
		t.Fatal("monitor did not reuse the existing pair of reads")
	}
}

func TestControllerMonitorBoundedIndependentSessionSnapshots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		states := make(chan Snapshot, 128)
		c := NewController(t.Context(), func(s Snapshot) { states <- s })
		defer c.Close()
		c.factory = func(Profile) (API, error) {
			return &controllerAPI{read: func(context.Context) Snapshot {
				time.Sleep(50 * time.Millisecond)
				return Snapshot{MachineError: "unavailable"}
			}}, nil
		}
		if err := c.SetRefreshSeconds(0); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		if err := c.Connect(testProfile(t, "first")); err != nil {
			t.Fatal(err)
		}
		first := waitSnapshot(t, states, func(s Snapshot) bool { return len(s.Monitor.Samples) == 1 })
		first.Monitor.Samples[0].MachineError = "modified by receiver"
		if controllerSnapshot(t, c).Monitor.Samples[0].MachineError != "unavailable" {
			t.Fatal("published samples share storage with controller")
		}
		for range 32 {
			c.Refresh()
			waitSnapshot(t, states, func(s Snapshot) bool { return !s.Refreshing })
		}
		m := controllerSnapshot(t, c).Monitor
		if len(m.Samples) != 30 || m.ConsecutiveFailures != 33 || !m.LastSuccessAt.IsZero() {
			t.Fatalf("incorrect rolling window or failure streak: %+v", m)
		}
		for i, sample := range m.Samples {
			want := start.Add(time.Duration(i+4) * 50 * time.Millisecond)
			if !sample.At.Equal(want) || sample.Duration != 50*time.Millisecond {
				t.Fatalf("sample %d out of order or incorrect duration: %+v", i, sample)
			}
		}
		if err := c.Connect(testProfile(t, "second")); err != nil {
			t.Fatal(err)
		}
		next := await(t, states)
		if next.Profile.Name != "second" || next.RefreshSeconds != 0 || len(next.Monitor.Samples) != 0 || next.Monitor.ConsecutiveFailures != 0 {
			t.Fatal("session history carried over or settings were lost")
		}
		waitSnapshot(t, states, func(s Snapshot) bool { return len(s.Monitor.Samples) == 1 })
		c.Disconnect()
		if got := controllerSnapshot(t, c); got.RefreshSeconds != 0 || len(got.Monitor.Samples) != 0 {
			t.Fatal("disconnect did not reset history while retaining manual refresh")
		}
	})
}

func TestControllerChangesIntervalDuringReadWithoutReconnecting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		release := make(chan struct{})
		api := &controllerAPI{read: func(ctx context.Context) Snapshot {
			if calls.Add(1) == 2 {
				select {
				case <-release:
				case <-ctx.Done():
				}
			}
			return machineSnapshot()
		}}
		c := NewController(t.Context(), func(Snapshot) {})
		defer c.Close()
		c.factory = func(Profile) (API, error) { return api, nil }
		if err := c.Connect(testProfile(t, "first")); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		c.SelectMachine("m-1")
		first := controllerSnapshot(t, c)
		if first.RefreshSeconds != 5 || calls.Load() != 1 {
			t.Fatal("expected an initial read and five-second default")
		}
		for _, seconds := range []int{-1, 1, 3, 15, 61} {
			if c.SetRefreshSeconds(seconds) == nil || controllerSnapshot(t, c).Revision != first.Revision {
				t.Fatalf("invalid interval %d affected state", seconds)
			}
		}
		set := func(seconds int) {
			t.Helper()
			if err := c.SetRefreshSeconds(seconds); err != nil {
				t.Fatal(err)
			}
			if s := controllerSnapshot(t, c); s.RefreshSeconds != seconds || s.Target() != first.Target() || api.closed.Load() != 0 {
				t.Fatalf("interval %d did not apply in place", seconds)
			}
		}
		synctest.Sleep(5 * time.Second)
		if calls.Load() != 2 || !controllerSnapshot(t, c).Refreshing {
			t.Fatal("default ticker did not start the second read")
		}
		set(2)
		synctest.Sleep(3 * time.Second)
		set(0)
		for range 5 {
			c.Refresh()
		}
		synctest.Wait()
		if calls.Load() != 2 {
			t.Fatal("timer or manual refresh reentered a pending read")
		}
		close(release)
		synctest.Sleep(time.Minute)
		if calls.Load() != 3 || len(controllerSnapshot(t, c).Monitor.Samples) != 3 {
			t.Fatal("manual refresh did not coalesce, or a disabled ticker fired")
		}
		for i, seconds := range []int{2, 5, 10, 30, 60} {
			set(seconds)
			synctest.Sleep(time.Duration(seconds)*time.Second - time.Nanosecond)
			if int(calls.Load()) != 3+i {
				t.Fatalf("early timer at %d seconds", seconds)
			}
			synctest.Sleep(time.Nanosecond)
			if int(calls.Load()) != 4+i {
				t.Fatalf("no read at %d seconds", seconds)
			}
		}
	})
}

func TestManualModeRefreshesAfterMachineActionWithoutReplay(t *testing.T) {
	var writes atomic.Int32
	c, states := workflowController(t, &workflowFake{lifecycle: func(context.Context, string, string) error {
		writes.Add(1)
		return nil
	}})
	if err := c.SetRefreshSeconds(0); err != nil {
		t.Fatal(err)
	}
	if err := c.ManageMachine(MachineCommand{Target: controllerSnapshot(t, c).Target(), Kind: "stop"}); err != nil {
		t.Fatal(err)
	}
	waitSnapshot(t, states, func(s Snapshot) bool { return len(s.Monitor.Samples) == 2 })
	c.Refresh()
	waitSnapshot(t, states, func(s Snapshot) bool { return len(s.Monitor.Samples) == 3 })
	if writes.Load() != 1 {
		t.Fatal("a refresh replayed a machine action")
	}
}
