//go:build darwin || linux

package machine

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/client"
)

const guestCapabilityLabel = "org.gaoge.gam.guest"

// ContainerTerminal is a live, connection-scoped PTY supervised by the GAM
// guest. It shares Local's Terminal operations but carries its own transport.
type ContainerTerminal struct {
	attach    client.ExecAttachResult
	ctx       context.Context
	cancel    context.CancelFunc
	encoder   *json.Encoder
	writeMu   sync.Mutex
	closeOnce sync.Once
	closeErr  error
	output    *io.PipeReader
	frames    *io.PipeReader
	done      chan struct{}
	result    ProcessResult
	waitErr   error
}

func (d *Docker) StartTerminal(ctx context.Context, id string, req Command, size TerminalSize) (*ContainerTerminal, error) {
	if len(req.Args) == 0 || req.Args[0] == "" || size.Rows == 0 || size.Cols == 0 {
		return nil, errors.New("command and positive terminal size required")
	}
	c, err := d.inspectOwned(ctx, id)
	if err != nil {
		return nil, err
	}
	if c.State == nil || c.State.Status != "running" {
		return nil, errors.New("machine must be running")
	}
	if c.Config.Labels[guestCapabilityLabel] != "1" {
		return nil, errors.New("terminal requires a GAM guest image")
	}
	created, err := d.client.ExecCreate(ctx, c.ID, client.ExecCreateOptions{
		Cmd: []string{guestCLI, "terminal-worker"}, WorkingDir: dockerWorkspacePath,
		AttachStdin: true, AttachStdout: true, AttachStderr: true,
	})
	if err != nil {
		return nil, err
	}
	attach, err := d.client.ExecAttach(ctx, created.ID, client.ExecAttachOptions{})
	if err != nil {
		return nil, fmt.Errorf("%w: guest terminal attach: %v", ErrOutcomeUnknown, err)
	}
	child, cancel := context.WithCancel(ctx)
	frameReader, frameWriter := io.Pipe()
	outReader, outWriter := io.Pipe()
	t := &ContainerTerminal{attach: attach, ctx: child, cancel: cancel, encoder: json.NewEncoder(attach.Conn), output: outReader, frames: frameReader, done: make(chan struct{})}
	go func() {
		_, err := stdcopy.StdCopy(frameWriter, io.Discard, attach.Reader)
		_ = frameWriter.CloseWithError(err)
	}()
	go t.receive(outWriter)
	if err = t.send(guestTerminalFrame{Type: "start", Command: &req, Size: size}); err != nil {
		_ = t.Close()
		return nil, err
	}
	go func() {
		tick := time.NewTicker(3 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-child.Done():
				_ = t.Close()
				return
			case <-t.done:
				return
			case <-tick.C:
				if t.send(guestTerminalFrame{Type: "heartbeat"}) != nil {
					_ = t.Close()
					return
				}
			}
		}
	}()
	return t, nil
}

func (t *ContainerTerminal) receive(output *io.PipeWriter) {
	defer close(t.done)
	defer t.frames.Close()
	defer func() { _ = output.CloseWithError(t.waitErr) }()
	scan := bufio.NewScanner(t.frames)
	scan.Buffer(make([]byte, 4096), 128<<10)
	for scan.Scan() {
		var f guestTerminalFrame
		if err := json.Unmarshal(scan.Bytes(), &f); err != nil {
			t.waitErr = fmt.Errorf("%w: invalid guest frame", ErrOutcomeUnknown)
			return
		}
		switch f.Type {
		case "output":
			// A caller may close its output stream while we drain the final
			// exit frame. Do not treat that as a physical process result.
			_, _ = output.Write(f.Data)
		case "exit":
			if f.Result == nil {
				t.waitErr = ErrOutcomeUnknown
				return
			}
			t.result = *f.Result
			if f.Error != "" {
				t.waitErr = errors.New(f.Error)
			}
			return
		case "error":
			t.waitErr = errors.New(f.Error)
			return
		default:
			t.waitErr = ErrOutcomeUnknown
			return
		}
	}
	t.waitErr = errors.Join(ErrOutcomeUnknown, scan.Err())
}

func (t *ContainerTerminal) send(f guestTerminalFrame) error {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	select {
	case <-t.done:
		return io.ErrClosedPipe
	default:
	}
	if err := t.attach.Conn.SetWriteDeadline(time.Now().Add(3 * time.Second)); err != nil {
		return err
	}
	return t.encoder.Encode(f)
}

func (t *ContainerTerminal) Read(p []byte) (int, error) { return t.output.Read(p) }
func (t *ContainerTerminal) Write(p []byte) (int, error) {
	total := 0
	for len(p) > 0 {
		n := min(len(p), 16<<10)
		if err := t.send(guestTerminalFrame{Type: "input", Data: p[:n]}); err != nil {
			return total, err
		}
		total += n
		p = p[n:]
	}
	return total, nil
}
func (t *ContainerTerminal) Resize(size TerminalSize) error {
	if size.Rows == 0 || size.Cols == 0 {
		return errors.New("positive terminal size required")
	}
	return t.send(guestTerminalFrame{Type: "resize", Size: size})
}
func (t *ContainerTerminal) Wait(ctx context.Context) (ProcessResult, error) {
	select {
	case <-t.done:
		return t.result, t.waitErr
	case <-ctx.Done():
		return ProcessResult{}, ctx.Err()
	}
}
func (t *ContainerTerminal) Close() error {
	t.closeOnce.Do(func() {
		t.cancel()
		_ = t.output.Close()
		select {
		case <-t.done:
			t.closeErr = t.waitErr
		default:
			sendErr := t.send(guestTerminalFrame{Type: "close"})
			select {
			case <-t.done:
				t.closeErr = t.waitErr
			case <-time.After(4 * time.Second):
				t.closeErr = errors.Join(ErrOutcomeUnknown, sendErr)
			}
		}
		t.attach.Close()
		_ = t.frames.Close()
		<-t.done
	})
	return t.closeErr
}
