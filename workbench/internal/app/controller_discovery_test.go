package app

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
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
					close(started)
					<-release
					return testProfile(t, "obsolete"), nil
				}
				return testProfile(t, "newer"), nil
			}
			c.factory = func(p Profile) (API, error) {
				a := &controllerTestAPI{}
				if p.Info().Name == "obsolete" {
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
			if (action == "disconnect" && s.Configured) || (action == "rediscover" && s.Profile.Name != "newer") {
				t.Fatal("stale discovery replaced a newer user action")
			}
		})
	}
}

func (a *controllerTestAPI) Read(context.Context) Snapshot { return InitialSnapshot() }
func (a *controllerTestAPI) OpenTerminal(context.Context, string, int, int) (*TerminalConn, error) {
	return nil, nil
}

func (a *controllerTestAPI) Close() {
	if a.closed != nil {
		a.one.Do(func() { close(a.closed) })
	}
}

func TestLocalDiscoveryDoesNotReplaceExplicitProfile(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	controller := NewController(ctx, func(Snapshot) {})
	defer controller.Close()

	started, release := make(chan struct{}), make(chan struct{})
	discoveredClosed := make(chan struct{})
	local, err := NewProfile("本机 GAM", "http://127.0.0.1:43123", "local-token")
	if err != nil {
		t.Fatal(err)
	}
	remote, err := NewProfile("远程节点", "https://gam.example.test", "remote-token")
	if err != nil {
		t.Fatal(err)
	}
	controller.discover = func(ctx context.Context) (Profile, error) {
		close(started)
		select {
		case <-release:
			return local, nil
		case <-ctx.Done():
			return Profile{}, ctx.Err()
		}
	}
	controller.factory = func(profile Profile) (API, error) {
		api := &controllerTestAPI{}
		if profile.Info().Name == local.Info().Name {
			api.closed = discoveredClosed
		}
		return api, nil
	}

	controller.DiscoverLocal()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("discovery did not run asynchronously")
	}
	if err := controller.Connect(remote); err != nil {
		t.Fatal(err)
	}
	close(release)
	select {
	case <-discoveredClosed:
	case <-time.After(time.Second):
		t.Fatal("stale discovery result was not discarded")
	}
	controller.mu.Lock()
	got := controller.state.Profile
	controller.mu.Unlock()
	if got != remote.Info() {
		t.Fatalf("discovery replaced explicit profile: %+v", got)
	}
}
