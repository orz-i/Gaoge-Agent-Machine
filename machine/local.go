// Package machine provides physical compute environments independently of agent runtimes.
package machine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/lifecycle"
)

var ErrClosed = lifecycle.ErrClosed

type State = v1.State

const (
	Running = v1.Running
	Stopped = v1.Stopped
)

// Info describes a live machine binding. Local IDs are scoped to the lifetime
// of the binding; the underlying workspace can outlive it.
type Info struct {
	ID        string `json:"id"`
	Backend   string `json:"backend"`
	Workspace string `json:"workspace"`
	State     State  `json:"state"`
}

// Local binds an existing workspace on the host. Process execution uses the
// caller's OS identity and is NOT a sandbox.
type Local struct {
	mu       sync.RWMutex
	patchMu  sync.Mutex
	info     Info
	root     *os.Root
	ctx      context.Context
	cancel   context.CancelFunc
	wg       sync.WaitGroup
	done     chan struct{}
	closeErr error
}

// OpenLocal binds an explicitly chosen existing directory. Closing the
// binding never removes the workspace or stops the host operating system.
func OpenLocal(workspace string) (*Local, error) {
	if workspace == "" {
		return nil, errors.New("workspace is required")
	}
	absolute, err := filepath.Abs(workspace)
	if err != nil {
		return nil, err
	}
	absolute, err = filepath.EvalSymlinks(absolute)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace: %w", err)
	}
	root, err := os.OpenRoot(absolute)
	if err != nil {
		return nil, fmt.Errorf("open workspace: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var id [16]byte
	rand.Read(id[:])
	return &Local{
		info: Info{ID: hex.EncodeToString(id[:]), Backend: "local", Workspace: absolute, State: Running},
		root: root, ctx: ctx, cancel: cancel, done: make(chan struct{}),
	}, nil
}

func (m *Local) Info() Info {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.info
}

func (m *Local) Close() error {
	m.mu.Lock()
	if m.info.State == Stopped {
		done := m.done
		m.mu.Unlock()
		<-done
		return m.closeErr
	}
	m.info.State = Stopped
	m.cancel()
	m.mu.Unlock()

	m.wg.Wait()
	m.closeErr = m.root.Close()
	close(m.done)
	return m.closeErr
}
