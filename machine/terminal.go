//go:build darwin || linux

package machine

import (
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
)

type TerminalSize struct {
	Rows uint16
	Cols uint16
}

// Terminal is a local PTY resource. Output remains available for draining
// after the process exits. Close releases the PTY and cancels a running process.
type Terminal struct {
	master          *os.File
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
	start := time.Now().UTC()
	master, err := pty.StartWithSize(p.cmd, &pty.Winsize{Rows: size.Rows, Cols: size.Cols})
	if err != nil {
		p.release()
		return nil, err
	}

	// The prepared process holds a live reference until its waiter finishes.
	// Track the separate PTY lifetime so Machine.Close also reclaims exited PTYs.
	m.wg.Add(1)
	t := &Terminal{master: master, done: make(chan struct{}), cancel: p.cancel, releaseResource: m.wg.Done}
	t.stopMachine = context.AfterFunc(m.ctx, func() { t.closeResource() })
	go func() {
		t.result, t.waitErr = p.wait(start)
		p.release()
		close(t.done)
	}()
	return t, nil
}

func (t *Terminal) Read(p []byte) (int, error) {
	n, err := t.master.Read(p)
	if errors.Is(err, syscall.EIO) {
		err = io.EOF
	}
	return n, err
}

func (t *Terminal) Write(p []byte) (int, error) { return t.master.Write(p) }

func (t *Terminal) Resize(size TerminalSize) error {
	if size.Rows == 0 || size.Cols == 0 {
		return errors.New("terminal size must be positive")
	}
	return pty.Setsize(t.master, &pty.Winsize{Rows: size.Rows, Cols: size.Cols})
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
		t.closeErr = t.master.Close()
		t.releaseResource()
	})
}

func (t *Terminal) Close() error {
	t.stopMachine()
	t.closeResource()
	<-t.done
	return t.closeErr
}
