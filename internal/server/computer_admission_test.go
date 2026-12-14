package server

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

func TestComputerConcurrentAdmissionLimits(t *testing.T) {
	s := newLocalTestServer(t)
	var starts atomic.Int32
	open := func(mid, kind string) error {
		_, err := s.openComputer(desktopHTTP("POST", "/", nil, nil), mid, kind, func(c *computerSession) error {
			starts.Add(1)
			if kind == "desktop" {
				c.desktop = &legacyMockDesktop{}
			} else {
				c.browser = &liveFakeBrowser{}
			}
			return nil
		})
		return err
	}
	for _, kind := range []string{"desktop", "browser"} {
		if err := open("local", kind); err != nil {
			t.Fatal(err)
		}
		if err := open("local", kind); !errors.Is(err, errComputerExists) {
			t.Fatalf("duplicate %s admission: %v", kind, err)
		}
	}
	results := make(chan error, 12)
	for i := range cap(results) {
		go func() { results <- open(fmt.Sprintf("%064x", i), "desktop") }()
	}
	var admitted int
	for range cap(results) {
		if err := <-results; err == nil {
			admitted++
		} else if !errors.Is(err, errComputerLimit) {
			t.Fatalf("unexpected admission error: %v", err)
		}
	}
	if admitted != 6 || starts.Load() != 8 {
		t.Fatalf("admitted %d additional desktops, started %d total", admitted, starts.Load())
	}
}

type lifecycleDesktopBackend struct {
	*desktopAdmissionBackend
	inspected chan struct{}
	surface   *mockDesktopController
}

func (b *lifecycleDesktopBackend) Inspect(context.Context, string) (machine.ContainerInfo, error) {
	close(b.inspected)
	return b.info, nil
}

func (b *lifecycleDesktopBackend) Remove(context.Context, string) error {
	b.surface.mu.Lock()
	defer b.surface.mu.Unlock()
	if b.surface.closed != 1 {
		return errors.New("removed machine before closing its desktop")
	}
	return nil
}

func TestComputerStartupAndTeardown(t *testing.T) {
	for _, teardown := range []string{"remove", "shutdown"} {
		t.Run(teardown, func(t *testing.T) {
			s := newLocalTestServer(t)
			backend := &lifecycleDesktopBackend{&desktopAdmissionBackend{}, make(chan struct{}), newMockDesktop()}
			backend.info.Info = machine.Info{ID: privateMachine, Backend: "container", State: machine.Running}
			s.docker = backend
			starting := make(chan struct{})
			opened := make(chan error, 1)
			go func() {
				_, err := s.openComputer(desktopHTTP("POST", "/", nil, nil), privateMachine, "desktop", func(c *computerSession) error {
					c.desktop = backend.surface
					close(starting)
					select {
					case <-backend.inspected:
					case <-c.ctx.Done():
					}
					return c.ctx.Err()
				})
				opened <- err
			}()
			waitDesktop(t, starting)
			if teardown == "remove" {
				w := authenticatedPreviewRequest(s, "DELETE", "/v1/machines/"+privateMachine, nil)
				if w.Code != 204 {
					t.Fatalf("remove: HTTP %d %s", w.Code, w.Body)
				}
			} else if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			if err := <-opened; teardown == "remove" && err != nil || teardown == "shutdown" && !errors.Is(err, context.Canceled) {
				t.Fatalf("concurrent startup: %v", err)
			}
			if backend.surface.closed != 1 || len(s.computerSessions(privateMachine, "desktop")) != 0 {
				t.Fatal("teardown left a desktop running or closed it twice")
			}
		})
	}
}
