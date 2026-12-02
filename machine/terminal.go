package machine

import (
	"context"
	"errors"
	"io"
	"sync"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
)

type TerminalSize = v1.TerminalSize

// terminalPTY is the host side of a local pseudo-terminal. Read returns
// io.EOF once the process side has closed; Close releases the PTY.
type terminalPTY interface {
	io.ReadWriteCloser
	Resize(TerminalSize) error
}

// Terminal is a local PTY resource. Output remains available for draining
// after the process exits. Close releases the PTY and cancels a running process.
type Terminal struct {
	pty             terminalPTY
	done            chan struct{}
	cancel          context.CancelFunc
	stopMachine     func() bool
	releaseResource func()
	once            sync.Once
	closeErr        error
	result          ProcessResult
	waitErr         error
}

// StartTerminal starts an argument vector in a new controlling terminal.
// The caller must close the terminal even after its process exits.
func (m *Local) StartTerminal(ctx context.Context, req Command, size TerminalSize) (*Terminal, error) {
	if size.Rows == 0 || size.Cols == 0 {
		return nil, errors.New("terminal size must be positive")
	}
	p, err := m.prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	pty, wait, err := startPTY(p, size)
	if err != nil {
		p.release()
		return nil, err
	}

	// The prepared process holds a live reference until its waiter finishes.
	// Track the separate PTY lifetime so Machine.Close also reclaims exited PTYs.
	m.wg.Add(1)
	t := &Terminal{pty: pty, done: make(chan struct{}), cancel: p.cancel, releaseResource: m.wg.Done}
	t.stopMachine = context.AfterFunc(m.ctx, func() { t.closeResource() })
	go func() {
		t.result, t.waitErr = wait()
		p.release()
		close(t.done)
	}()
	return t, nil
}

func (t *Terminal) Read(p []byte) (int, error)  { return t.pty.Read(p) }
func (t *Terminal) Write(p []byte) (int, error) { return t.pty.Write(p) }

func (t *Terminal) Resize(size TerminalSize) error {
	if size.Rows == 0 || size.Cols == 0 {
		return errors.New("terminal size must be positive")
	}
	return t.pty.Resize(size)
}

// Wait cancels only the wait if ctx expires. The context passed to
// StartTerminal, or Close, controls the process.
func (t *Terminal) Wait(ctx context.Context) (ProcessResult, error) {
	select {
	case <-t.done:
		return t.result, t.waitErr
	case <-ctx.Done():
		return ProcessResult{}, ctx.Err()
	}
}

func (t *Terminal) closeResource() {
	t.once.Do(func() {
		t.cancel()
		t.closeErr = t.pty.Close()
		t.releaseResource()
	})
}

func (t *Terminal) Close() error {
	t.stopMachine()
	t.closeResource()
	<-t.done
	return t.closeErr
}
