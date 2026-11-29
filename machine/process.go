//go:build darwin || linux

package machine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"syscall"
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

type preparedProcess struct {
	cmd           *exec.Cmd
	cancel        context.CancelFunc
	release       func()
	killDelivered atomic.Bool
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
	p := &preparedProcess{cancel: cancel}
	p.release = func() {
		stop()
		cancel()
		m.wg.Done()
	}
	cmd := exec.CommandContext(child, req.Args[0], req.Args[1:]...)
	cmd.Dir = filepath.Join(m.info.Workspace, dir)
	cmd.WaitDelay = 2 * time.Second
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		if err == nil {
			p.killDelivered.Store(true)
		}
		return err
	}
	p.cmd = cmd
	return p, nil
}

func (p *preparedProcess) wait(start time.Time) (ProcessResult, error) {
	err := p.cmd.Wait()
	result := ProcessResult{StartedAt: start, FinishedAt: time.Now().UTC(), ExitCode: -1}
	if state := p.cmd.ProcessState; state != nil {
		result.ExitCode = state.ExitCode()
		if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
			result.Signal = status.Signal().String()
			result.Cancelled = p.killDelivered.Load() && status.Signal() == syscall.SIGKILL
		}
	}
	var exitErr *exec.ExitError
	// A nonzero exit or a signal is an observed process result, not a
	// dispatch/transport error. Other errors retain their own semantics.
	if errors.As(err, &exitErr) {
		err = nil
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
	p.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	p.cmd.Stdin = streams.Stdin
	p.cmd.Stdout = streams.Stdout
	p.cmd.Stderr = streams.Stderr
	start := time.Now().UTC()
	if err := p.cmd.Start(); err != nil {
		return ProcessResult{}, fmt.Errorf("start process: %w", err)
	}
	return p.wait(start)
}
