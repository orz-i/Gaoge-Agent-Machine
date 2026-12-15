package app

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
)

// Call after synctest.Wait, while the readers are blocked or have returned.
func requireTaskOutputPair(t *testing.T, calls <-chan string) {
	t.Helper()
	if len(calls) != 2 {
		t.Fatalf("expected both streams, got %d calls", len(calls))
	}
	a, b := <-calls, <-calls
	if a == "stderr" {
		a, b = b, a
	}
	if a != "stdout" || b != "stderr" {
		t.Fatalf("unexpected streams %q and %q", a, b)
	}
}

func taskOutputController(t *testing.T) (*Controller, *regressionWorkflowAPI) {
	t.Helper()
	api := &regressionWorkflowAPI{
		query: func(_ context.Context, mid, id string) (v1.OperationReceipt, error) {
			return v1.OperationReceipt{ID: id, MachineID: mid, Generation: "g1", State: v1.OperationRunning}, nil
		},
		events: func(context.Context, string, string, int64, int64) (OperationEvents, error) {
			t.Error("unexpected SSE request")
			return nil, context.Canceled
		},
	}
	c, _ := regressionController(t, api)
	if err := c.TrackTask(controllerSnapshot(t, c).Target(), "known"); err != nil {
		t.Fatal(err)
	}
	synctest.Wait()
	return c, api
}

func startTaskOutput(t *testing.T, c *Controller) {
	t.Helper()
	s := controllerSnapshot(t, c)
	if err := c.ManageTask(s.ProfileGeneration, s.SelectedTask, "output"); err != nil {
		t.Fatal(err)
	}
	synctest.Wait()
}

func TestTaskOutputRejectsInvalidQueryBeforeReading(t *testing.T) {
	for _, tc := range []struct {
		name, mid, id, generation string
		err                       error
	}{
		{"machine", "other", "known", "g1", nil},
		{"operation", "local", "other", "g1", nil},
		{"generation", "local", "known", "g2", nil},
		{"query error", "local", "known", "g1", context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, api := taskOutputController(t)
				api.query = func(context.Context, string, string) (v1.OperationReceipt, error) {
					return v1.OperationReceipt{ID: tc.id, MachineID: tc.mid, Generation: tc.generation, State: v1.OperationRunning}, tc.err
				}
				api.output = func(context.Context, string, string, string, int64, int) (v1.OutputChunk, error) {
					t.Error("read output without a matching, successful query")
					return v1.OutputChunk{}, context.Canceled
				}
				startTaskOutput(t, c)
				got := controllerSnapshot(t, c).Tasks[0]
				if got.Streaming || got.Error == "" || got.Receipt.MachineID != "local" || got.Receipt.ID != "known" || got.Receipt.Generation != "g1" {
					t.Fatalf("failed query changed the binding or left the watch active: %+v", got)
				}
			})
		})
	}
}

func TestTaskOutputPartialFailureAndResume(t *testing.T) {
	for _, failed := range []string{"stdout", "stderr"} {
		t.Run(failed, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, api := taskOutputController(t)
				reading, release := make(chan string, 2), make(chan struct{})
				api.output = func(ctx context.Context, _, _, stream string, offset int64, limit int) (v1.OutputChunk, error) {
					reading <- stream
					if offset != 0 || limit != 32<<10 {
						t.Errorf("initial %s range = %d / %d", stream, offset, limit)
					}
					if stream == failed {
						select {
						case <-release:
							return v1.OutputChunk{}, &client.APIError{Status: http.StatusConflict}
						case <-ctx.Done():
							return v1.OutputChunk{}, ctx.Err()
						}
					}
					return v1.OutputChunk{Data: []byte("a😀"), NextOffset: 5}, nil
				}
				startTaskOutput(t, c)
				requireTaskOutputPair(t, reading)
				close(release) // the other read has already returned successfully
				synctest.Wait()
				prefix := ""
				if failed == "stderr" {
					prefix = "a😀"
				}
				got := controllerSnapshot(t, c).Tasks[0]
				if got.Streaming || got.Details != "HTTP 409" || got.Stdout != prefix || got.StdoutOffset != int64(len(prefix)) || got.Stderr != "" || got.StderrOffset != 0 {
					t.Fatalf("partial recovery = %+v", got)
				}

				api.query = func(_ context.Context, mid, id string) (v1.OperationReceipt, error) {
					return v1.OperationReceipt{ID: id, MachineID: mid, Generation: "g1", State: v1.OperationSucceeded}, nil
				}
				api.output = func(_ context.Context, _, _, stream string, offset int64, _ int) (v1.OutputChunk, error) {
					reading <- stream
					want := int64(0)
					if stream == "stdout" {
						want = int64(len(prefix))
					}
					if offset != want {
						t.Errorf("resumed %s at %d, want %d", stream, offset, want)
					}
					return v1.OutputChunk{Data: []byte("!"), NextOffset: offset + 1, Complete: true}, nil
				}
				startTaskOutput(t, c)
				requireTaskOutputPair(t, reading)
				got = controllerSnapshot(t, c).Tasks[0]
				if got.Streaming || got.Error != "" || got.Stdout != prefix+"!" || got.Stderr != "!" {
					t.Fatalf("resumed output = %+v", got)
				}
			})
		})
	}
}

func TestTaskOutputFailureCancelsBlockedPeer(t *testing.T) {
	for _, tc := range []struct {
		name, stream string
		chunk        v1.OutputChunk
		err          error
	}{
		{"stdout failure", "stdout", v1.OutputChunk{}, &client.APIError{Status: http.StatusForbidden}},
		{"stderr failure", "stderr", v1.OutputChunk{}, &client.APIError{Status: http.StatusConflict}},
		{"offset gap", "stdout", v1.OutputChunk{NextOffset: 1}, nil},
		{"oversized", "stderr", v1.OutputChunk{Data: make([]byte, taskChunkSize+1), NextOffset: taskChunkSize + 1}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, api := taskOutputController(t)
				reading, release := make(chan string, 2), make(chan struct{})
				var peerErr error
				api.output = func(ctx context.Context, _, _, stream string, _ int64, _ int) (v1.OutputChunk, error) {
					reading <- stream
					if stream == tc.stream {
						select {
						case <-release:
							return tc.chunk, tc.err
						case <-ctx.Done():
							return v1.OutputChunk{}, ctx.Err()
						}
					}
					<-ctx.Done()
					peerErr = ctx.Err()
					return v1.OutputChunk{}, peerErr
				}
				startTaskOutput(t, c)
				requireTaskOutputPair(t, reading) // both in flight before either can finish
				close(release)
				synctest.Wait()
				got := controllerSnapshot(t, c).Tasks[0]
				if peerErr != context.Canceled || got.Streaming || got.Error == "" || got.Details != requestFailure(tc.err).Details || got.StdoutOffset != 0 || got.StderrOffset != 0 {
					t.Fatalf("peer = %v, recovery = %+v", peerErr, got)
				}
			})
		})
	}
}

func TestTaskOutputParentCancellationBetweenRequests(t *testing.T) {
	for _, tc := range []struct {
		name   string
		offset int64
	}{
		{"after query", 0},
		{"before SSE", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, api := taskOutputController(t)
				api.query = func(_ context.Context, mid, id string) (v1.OperationReceipt, error) {
					return v1.OperationReceipt{ID: id, MachineID: mid, Generation: "g1", State: v1.OperationSucceeded}, nil
				}
				api.output = func(context.Context, string, string, string, int64, int) (v1.OutputChunk, error) {
					if tc.offset == 0 {
						t.Error("started a read after cancellation")
					}
					return v1.OutputChunk{Data: []byte("x"), NextOffset: 1}, nil // more output remains
				}
				// Cancel the parent during publication without changing the watch generation.
				c.publish = func(s Snapshot) {
					task := s.Tasks[0]
					if task.Streaming && task.Receipt.Terminal() && task.StdoutOffset == tc.offset {
						c.cancel()
					}
				}
				startTaskOutput(t, c)
				got := controllerSnapshot(t, c).Tasks[0]
				if got.Streaming || got.Details != "request_cancelled" || got.StdoutOffset != tc.offset || got.StderrOffset != tc.offset {
					t.Fatalf("cancelled watch = %+v", got)
				}
			})
		})
	}
}

func TestTaskOutputCloseOrReplaceCancelsBothReads(t *testing.T) {
	for _, action := range []string{"close", "replace"} {
		t.Run(action, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, api := taskOutputController(t)
				query := make(chan struct{})
				reading, stopped := make(chan string, 2), make(chan string, 2)
				api.query = func(ctx context.Context, mid, id string) (v1.OperationReceipt, error) {
					select {
					case <-query:
						return v1.OperationReceipt{ID: id, MachineID: mid, Generation: "g1", State: v1.OperationSucceeded}, nil
					case <-ctx.Done():
						return v1.OperationReceipt{}, ctx.Err()
					}
				}
				api.output = func(ctx context.Context, _, _, stream string, _ int64, _ int) (v1.OutputChunk, error) {
					reading <- stream
					<-ctx.Done()
					if ctx.Err() == context.Canceled {
						stopped <- stream
					}
					// A response can race the cancellation of the old observation.
					return v1.OutputChunk{Data: []byte("late"), NextOffset: 4}, nil
				}
				startTaskOutput(t, c)
				if len(reading) != 0 {
					t.Fatal("started reading before query completed")
				}
				close(query)
				synctest.Wait()
				requireTaskOutputPair(t, reading)
				if len(stopped) != 0 {
					t.Fatal("output stopped before the watch changed")
				}
				want := ""
				if action == "close" {
					c.Close()
					synctest.Wait()
				} else {
					want = "new"
					api.output = func(context.Context, string, string, string, int64, int) (v1.OutputChunk, error) {
						return v1.OutputChunk{Data: []byte(want), NextOffset: int64(len(want)), Complete: true}, nil
					}
					startTaskOutput(t, c) // same key, new watch generation
				}
				requireTaskOutputPair(t, stopped)
				got := controllerSnapshot(t, c).Tasks[0]
				if got.Streaming || got.Error != "" || got.Stdout != want || got.Stderr != want {
					t.Fatalf("obsolete observation changed the task: %+v", got)
				}
			})
		})
	}
}

func BenchmarkTaskOutputRecovery(b *testing.B) {
	task := Task{MachineID: "local", ID: "known", Streaming: true}
	receipt := v1.OperationReceipt{MachineID: task.MachineID, ID: task.ID, Generation: "g1", State: v1.OperationSucceeded}
	chunk := v1.OutputChunk{Data: make([]byte, taskChunkSize), NextOffset: taskChunkSize, Complete: true}
	provider, ok := newRefreshAPI(b, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(25 * time.Millisecond)
		var response any
		switch r.URL.Path {
		case "/v1/machines/local/operations/known":
			response = receipt
		case "/v1/machines/local/operations/known/output":
			response = chunk
		default:
			http.NotFound(w, r)
			return
		}
		if err := json.NewEncoder(w).Encode(response); err != nil {
			b.Error(err)
		}
	}).(workflowProvider)
	if !ok {
		b.Fatal("GAM client does not provide workflows")
	}
	api := provider.Workflows()
	c := NewController(b.Context(), func(Snapshot) {})
	defer c.Close()
	c.session = &session{ctx: c.ctx, cancel: c.cancel}
	c.state.SelectedTask = task.Key()
	c.state.Tasks = []Task{task}
	for b.Loop() {
		c.state.Tasks[0] = task
		c.tasks.followTask(c.ctx, c.session, api, task.Key(), task.MachineID, task.ID, 0, 0, 0)
		got := c.state.Tasks[0]
		if got.Streaming || got.Error != "" || got.StdoutOffset != taskChunkSize || got.StderrOffset != taskChunkSize {
			b.Fatalf("incomplete recovery: %d / %d, %s", got.StdoutOffset, got.StderrOffset, got.Error)
		}
	}
	b.ReportMetric(float64(c.state.Revision)/float64(b.N), "snapshots/op")
}
