package app

import (
	"context"
	"sync"
	"testing"
	"time"
)

type controllerTestAPI struct {
	closed chan struct{}
	one    sync.Once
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
