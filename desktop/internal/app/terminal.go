package app

import (
	"context"
	"errors"
	"io"
	"sync"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/client"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

// TerminalOutcome separates a server-observed process exit from a transport
// failure or a local close. Neither EOF nor Close invents a ProcessResult.
type TerminalOutcome struct {
	Result *machine.ProcessResult
	Err    error
	Closed bool
}

type terminalStream interface {
	Next() (v1.TerminalMessage, error)
	Input([]byte) error
	Resize(rows, cols uint16) error
	Close() error
}

// TerminalConn is MyGo beta.9's Options.Conn. Reads pull one GAM frame at a
// time (the client caps frames at 256 KiB); there is no output queue. MyGo runs
// Read, Write and Resize on workers. Close also interrupts a blocked socket.
type TerminalConn struct {
	stream terminalStream
	cancel context.CancelFunc
	done   chan struct{}

	readMu     sync.Mutex
	pending    []byte
	pendingErr error
	writeMu    sync.Mutex
	mu         sync.Mutex
	finished   bool
	outcome    TerminalOutcome
	closeOnce  sync.Once
	closeErr   error
}

var (
	_ io.ReadWriteCloser                        = (*TerminalConn)(nil)
	_ interface{ Resize(cols, rows int) error } = (*TerminalConn)(nil)
)

func terminalSize(cols, rows int) (machine.TerminalSize, error) {
	if cols < 1 || cols > 65535 || rows < 1 || rows > 65535 {
		return machine.TerminalSize{}, errors.New("终端行列须为 1–65535")
	}
	return machine.TerminalSize{Rows: uint16(rows), Cols: uint16(cols)}, nil
}

func OpenTerminal(ctx context.Context, c *client.Client, id string, cols, rows int) (*TerminalConn, error) {
	size, err := terminalSize(cols, rows)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	// An empty command deliberately lets GAM choose this machine's shell.
	stream, err := c.OpenTerminal(ctx, id, machine.Command{}, size)
	if err != nil {
		cancel()
		return nil, err
	}
	return newTerminalConn(ctx, cancel, stream), nil
}

func newTerminalConn(ctx context.Context, cancel context.CancelFunc, stream terminalStream) *TerminalConn {
	t := &TerminalConn{stream: stream, cancel: cancel, done: make(chan struct{})}
	context.AfterFunc(ctx, func() {
		_ = t.Close() //nolint:errcheck // Cancellation cleanup may race the socket close already recorded by TerminalConn.
	})
	return t
}

func (t *TerminalConn) Done() <-chan struct{} { return t.done }

func (t *TerminalConn) Outcome() TerminalOutcome {
	t.mu.Lock()
	defer t.mu.Unlock()
	outcome := t.outcome
	if outcome.Result != nil {
		result := *outcome.Result
		outcome.Result = &result
	}
	return outcome
}

func (t *TerminalConn) ended() bool {
	select {
	case <-t.done:
		return true
	default:
		return false
	}
}

func (t *TerminalConn) finish(outcome TerminalOutcome) {
	t.mu.Lock()
	if !t.finished {
		t.finished, t.outcome = true, outcome
		close(t.done)
	} else if outcome.Result != nil && t.outcome.Result == nil {
		// A reader may already have observed an exit frame while a writer
		// reported failure. Keep that evidence alongside the transport error.
		result := *outcome.Result
		t.outcome.Result = &result
	}
	t.mu.Unlock()
	t.closeOnce.Do(func() {
		t.cancel()
		t.closeErr = t.stream.Close()
	})
}

func (t *TerminalConn) readError() error {
	if err := t.Outcome().Err; err != nil {
		return err
	}
	return io.EOF
}

func (t *TerminalConn) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	t.readMu.Lock()
	defer t.readMu.Unlock()
	for {
		if len(t.pending) > 0 {
			n := copy(p, t.pending)
			t.pending = t.pending[n:]
			if len(t.pending) == 0 {
				t.pending = nil
				if err := t.pendingErr; err != nil {
					t.pendingErr = nil
					t.finish(TerminalOutcome{Err: err})
					return n, err
				}
			}
			return n, nil
		}
		if t.ended() {
			return 0, t.readError()
		}
		msg, err := t.stream.Next()
		if msg.Type == "output" && len(msg.Data) > 0 {
			t.pending, t.pendingErr = msg.Data, err
			continue
		}
		if err != nil {
			t.finish(TerminalOutcome{Err: err})
			return 0, t.readError()
		}
		switch msg.Type {
		case "output": // Empty output is not stream EOF or a zero-progress read.
			continue
		case "exit":
			if msg.Result != nil {
				result := *msg.Result
				t.finish(TerminalOutcome{Result: &result})
				return 0, io.EOF
			}
			fallthrough
		default:
			err = errors.New("GAM 终端响应无效")
			t.finish(TerminalOutcome{Err: err})
			return 0, err
		}
	}
}

func (t *TerminalConn) Write(p []byte) (int, error) {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	n := 0
	for len(p) > 0 {
		if t.ended() {
			return n, io.ErrClosedPipe
		}
		// Bound JSON/base64 expansion below GAM's WebSocket frame limit. n
		// counts complete Input calls; a failed frame is never reported sent.
		chunk := p[:min(len(p), 16<<10)]
		if err := t.stream.Input(chunk); err != nil {
			t.finish(TerminalOutcome{Err: err})
			return n, err
		}
		n += len(chunk)
		p = p[len(chunk):]
	}
	return n, nil
}

func (t *TerminalConn) Resize(cols, rows int) error {
	size, err := terminalSize(cols, rows)
	if err != nil {
		return err
	}
	if t.ended() {
		return io.ErrClosedPipe
	}
	// MyGo is cols,rows; GAM is rows,cols.
	if err := t.stream.Resize(size.Rows, size.Cols); err != nil {
		t.finish(TerminalOutcome{Err: err})
		return err
	}
	return nil
}

func (t *TerminalConn) Close() error {
	t.finish(TerminalOutcome{Closed: true})
	return t.closeErr
}
