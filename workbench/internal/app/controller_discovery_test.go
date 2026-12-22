package app

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type controllerTestAPI struct {
	closed chan struct{}
	one    sync.Once
}

func TestControllerCloseCancelsDiscovery(t *testing.T) {
	started := make(chan context.Context, 1)
	finished := make(chan struct{})
	c := NewController(context.Background(), func(Snapshot) {})
	t.Cleanup(c.Close)
	c.discover = func(ctx context.Context) (Profile, error) {
		started <- ctx
		<-ctx.Done()
		close(finished)
		return Profile{}, ctx.Err()
	}
	c.DiscoverLocal()
	ctx := await(t, started)
	c.Close()
	await(t, ctx.Done())
	await(t, finished)
}

func TestDiscoveryCannotUndoDisconnectOrNewerRediscovery(t *testing.T) {
	for _, action := range []string{"disconnect", "rediscover"} {
		t.Run(action, func(t *testing.T) {
			started, release, discarded := make(chan struct{}), make(chan struct{}), make(chan struct{})
			states := make(chan Snapshot, 32)
			c := NewController(context.Background(), func(s Snapshot) { states <- s })
			t.Cleanup(c.Close)
			var calls atomic.Int32
			c.discover = func(context.Context) (Profile, error) {
				if calls.Add(1) == 1 {
					return testProfile(t, "obsolete"), nil
				}
				return testProfile(t, "newer"), nil
			}
			c.factory = func(p Profile) (API, error) {
				a := &controllerTestAPI{}
				if p.Info().Name == "obsolete" {
					// Supersede an already verified profile during client setup.
					close(started)
					<-release
					a.closed = discarded
				}
				return a, nil
			}
			c.DiscoverLocal()
			await(t, started)
			if action == "disconnect" {
				c.Disconnect()
			} else {
				c.RediscoverLocal()
				waitSnapshot(t, states, func(s Snapshot) bool { return s.Profile.Name == "newer" })
			}
			close(release)
			await(t, discarded)
			s := controllerSnapshot(t, c)
			if action == "disconnect" && (s.Configured || s.DiscoveryMessage != "") {
				t.Fatal("stale discovery undid disconnect")
			}
			if s.Discovering || (action == "rediscover" && (s.Profile.Name != "newer" || s.DiscoveryMessage == "")) {
				t.Fatal("stale discovery replaced a newer user action")
			}
		})
	}
}

func (a *controllerTestAPI) VerifyAdmission(context.Context) error { return nil }
func (a *controllerTestAPI) Read(context.Context) Snapshot         { return InitialSnapshot() }
func (a *controllerTestAPI) OpenTerminal(context.Context, string, int, int) (*TerminalConn, error) {
	return nil, nil
}

func (a *controllerTestAPI) Close() {
	if a.closed != nil {
		a.one.Do(func() { close(a.closed) })
	}
}

func TestLocalDiscoveryDoesNotReplaceExplicitProfile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := NewController(t.Context(), func(Snapshot) {})
		defer c.Close()
		started := make(chan context.Context, 1)
		c.discover = func(ctx context.Context) (Profile, error) {
			started <- ctx
			<-ctx.Done()
			return Profile{}, errors.New("obsolete-error")
		}
		c.factory = func(Profile) (API, error) { return &controllerTestAPI{}, nil }
		c.DiscoverLocalAt("")
		ctx := await(t, started)
		explicit := testProfile(t, "explicit")
		if err := c.Connect(explicit); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		got := controllerSnapshot(t, c)
		if !errors.Is(ctx.Err(), context.Canceled) || got.Profile != explicit.Info() || got.Discovering || got.DiscoveryMessage != "" {
			t.Fatalf("explicit connection did not supersede discovery: %+v", got)
		}
	})
}

func TestControllerDiscoveryTimeoutAndSupersededFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := NewController(t.Context(), func(Snapshot) {})
		defer c.Close()
		started := make(chan context.Context, 2)
		c.discover = func(ctx context.Context) (Profile, error) {
			started <- ctx
			<-ctx.Done()
			return Profile{}, errors.New("private-server-message")
		}
		c.DiscoverLocal()
		first := await(t, started)
		c.RediscoverLocalAt("")
		second := await(t, started)
		synctest.Wait()
		pending := controllerSnapshot(t, c)
		if !errors.Is(first.Err(), context.Canceled) || !pending.Discovering || pending.DiscoveryMessage == "" {
			t.Fatal("older failure overwrote rediscovery progress")
		}
		synctest.Sleep(3 * time.Second)
		got := controllerSnapshot(t, c)
		if !errors.Is(second.Err(), context.DeadlineExceeded) || got.Configured || got.Discovering {
			t.Fatal("timed out discovery remained active")
		}
		if got.DiscoveryMessage == pending.DiscoveryMessage || got.DiscoveryMessage == "" || strings.Contains(got.DiscoveryMessage, "private-server-message") {
			t.Fatalf("unsafe or missing timeout result: %+v", got)
		}
	})
}

func TestControllerDiscoversVerifiedCustomDirectoryAndKeepsSessionOnFailure(t *testing.T) {
	first := newDiscoveryFixture(t)
	second := newDiscoveryFixture(t)
	stale := newDiscoveryFixture(t)
	stale.live.PID++
	states := make(chan Snapshot, 32)
	c := NewController(t.Context(), func(s Snapshot) { states <- s })
	defer c.Close()
	if err := c.SetRefreshSeconds(0); err != nil {
		t.Fatal(err)
	}
	c.discover = func(context.Context) (Profile, error) {
		t.Error("custom directory used default discovery")
		return Profile{}, errors.New("unexpected default")
	}
	c.DiscoverLocalAt(filepath.Join(first.dir, "private-missing-directory"))
	checking := waitSnapshot(t, states, func(s Snapshot) bool { return s.Discovering })
	failed := await(t, states)
	if checking.DiscoveryMessage == "" || failed.Discovering || failed.Configured || failed.DiscoveryMessage == "" || strings.Contains(failed.DiscoveryMessage, "private-missing-directory") {
		t.Fatal("automatic discovery did not report a safe failure")
	}
	c.DiscoverLocalAt(first.dir)
	connected := waitSnapshot(t, states, func(s Snapshot) bool { return len(s.Monitor.Samples) == 1 })
	if connected.Discovering || connected.DiscoveryMessage == "" || connected.DiscoveryMessage == failed.DiscoveryMessage || connected.Profile.Endpoint != first.server.URL || first.requests.Load() != 2 {
		t.Fatal("custom discovery did not verify the listener and start one read")
	}
	c.DiscoverLocalAt(second.dir)
	if controllerSnapshot(t, c).Revision != connected.Revision {
		t.Fatal("automatic discovery ran while connected")
	}
	c.RediscoverLocalAt(stale.dir)
	kept := waitSnapshot(t, states, func(s Snapshot) bool { return !s.Discovering })
	if kept.DiscoveryMessage == "" || kept.DiscoveryMessage == connected.DiscoveryMessage || kept.ProfileGeneration != connected.ProfileGeneration || kept.Profile != connected.Profile || stale.requests.Load() != 1 {
		t.Fatal("a stale custom runtime replaced the active session or failed silently")
	}
	c.Refresh()
	waitSnapshot(t, states, func(s Snapshot) bool { return len(s.Monitor.Samples) == 2 })
	c.RediscoverLocalAt(second.dir)
	replaced := waitSnapshot(t, states, func(s Snapshot) bool { return s.Profile.Endpoint == second.server.URL && !s.Refreshing })
	if replaced.Discovering || replaced.ProfileGeneration == kept.ProfileGeneration || replaced.RefreshSeconds != 0 || len(replaced.Monitor.Samples) != 1 || second.requests.Load() != 2 {
		t.Fatal("manual rediscovery did not start a fresh session with the chosen settings")
	}
}
