package machine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"time"
)

// Command is an argument vector, not an implicit shell expression. Dir is
// relative to the bound workspace; the process itself is trusted host code.
type Command struct {
	Args []string
	Dir  string
}

type Streams struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

type ProcessResult struct {
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	ExitCode   int       `json:"exit_code"`
	Signal     string    `json:"signal,omitempty"`
	Cancelled  bool      `json:"cancelled"`
}

// preparedProcess is a validated, not yet started command. ctx is the
// process lifetime (caller context joined with Machine.Close); platform holds
// OS-specific process state owned by process_<os>.go.
type preparedProcess struct {
	cmd           *exec.Cmd
	ctx           context.Context
	cancel        context.CancelFunc
	release       func()
	killDelivered atomic.Bool
	platform      processPlatform
}

func (m *Local) prepare(ctx context.Context, req Command) (*preparedProcess, error) {
	if len(req.Args) == 0 || req.Args[0] == "" {
		return nil, errors.New("command argv is required")
	}
	dir := req.Dir
	if dir == "" {
		dir = "."
	}
	dir, err := localPath(dir)
	if err != nil {
		return nil, err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.info.State != Running {
		return nil, ErrClosed
	}
	info, err := m.root.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("command directory is not a directory")
	}
	child, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(m.ctx, cancel)
	m.wg.Add(1)
	p := &preparedProcess{ctx: child, cancel: cancel}
	p.release = func() {
		stop()
		cancel()
		m.wg.Done()
	}
	cmd := exec.CommandContext(child, req.Args[0], req.Args[1:]...)
	cmd.Dir = filepath.Join(m.info.Workspace, dir)
	cmd.WaitDelay = 2 * time.Second
	cmd.Cancel = p.killTree
	p.cmd = cmd
	return p, nil
}

func (p *preparedProcess) wait(start time.Time) (ProcessResult, error) {
	err := p.cmd.Wait()
	result := ProcessResult{StartedAt: start, FinishedAt: time.Now().UTC(), ExitCode: -1}
	var exitErr *exec.ExitError
	// A nonzero exit or a signal is an observed process result, not a
	// dispatch/transport error. Other errors retain their own semantics.
	if errors.As(err, &exitErr) {
		err = nil
	}
	if state := p.cmd.ProcessState; state != nil {
		err = errors.Join(err, p.platform.observeExit(state, &result, &p.killDelivered))
	}
	return result, err
}

// Run waits for the actual process result. Context cancellation terminates
// the process group and waits for the leader. Descendants that deliberately
// leave the group are outside this trusted-local execution contract.
func (m *Local) Run(ctx context.Context, req Command, streams Streams) (ProcessResult, error) {
	p, err := m.prepare(ctx, req)
	if err != nil {
		return ProcessResult{}, err
	}
	defer p.release()
	p.cmd.Stdin = streams.Stdin
	p.cmd.Stdout = streams.Stdout
	p.cmd.Stderr = streams.Stderr
	start := time.Now().UTC()
	if err := p.startTree(); err != nil {
		return ProcessResult{}, fmt.Errorf("start process: %w", err)
	}
	return p.wait(start)
}
