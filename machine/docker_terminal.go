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
	transport    containerTerminalTransport
	ctx          context.Context
	cancel       context.CancelFunc
	writeMu      sync.Mutex
	writeTimeout time.Duration // protected by writeMu, set before strict desktop input
	closeOnce    sync.Once
	closeErr     error
	output       *io.PipeReader
	frames       *io.PipeReader
	done         chan struct{}
	result       ProcessResult
	waitErr      error
}

type dockerTerminalTransport struct {
	attach client.ExecAttachResult
}

func (d *dockerTerminalTransport) WriteFrame(data []byte, deadline time.Duration) error {
	if err := d.attach.Conn.SetWriteDeadline(time.Now().Add(deadline)); err != nil {
		return err
	}
	n, err := d.attach.Conn.Write(data)
	if err == nil && n != len(data) {
		return io.ErrShortWrite
	}
	return err
}

func (d *dockerTerminalTransport) ReadFrames(dst *io.PipeWriter) {
	_, err := stdcopy.StdCopy(dst, io.Discard, d.attach.Reader)
	// CloseWithError always returns nil and delivers the copy error to the reader.
	dst.CloseWithError(err)
}

func (d *dockerTerminalTransport) Close() error {
	d.attach.Close()
	return nil
}

func (d *Docker) StartTerminal(ctx context.Context, id string, req Command, size TerminalSize) (*ContainerTerminal, error) {
	return d.startTerminal(ctx, id, req, size, nil)
}

func (d *Docker) startTerminal(ctx context.Context, id string, req Command, size TerminalSize, beforeStart func(context.Context) error) (*ContainerTerminal, error) {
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
		return nil, dockerError(err)
	}
	attach, err := d.client.ExecAttach(ctx, created.ID, client.ExecAttachOptions{})
	if err != nil {
		return nil, fmt.Errorf("%w: guest terminal attach: %w", ErrOutcomeUnknown, dockerError(err))
	}
	// The supervisor is attached to a specific run and still waiting for its
	// first frame. A restart between inspection and exec must not launch a UI.
	if beforeStart != nil {
		if err := beforeStart(ctx); err != nil {
			attach.Close()
			return nil, err
		}
	}
	return startContainerTerminalWithTransport(ctx, &dockerTerminalTransport{attach: attach}, req, size)
}

func startContainerTerminalWithTransport(ctx context.Context, transport containerTerminalTransport, req Command, size TerminalSize) (*ContainerTerminal, error) {
	t := newContainerTerminalWithTransport(ctx, transport)
	if err := t.send(guestTerminalFrame{Type: "start", Command: &req, Size: size}); err != nil {
		return nil, errors.Join(fmt.Errorf("%w: send guest terminal start: %w", ErrOutcomeUnknown, err), t.Close())
	}
	go t.keepAlive()
	return t, nil
}

func newContainerTerminalWithTransport(ctx context.Context, transport containerTerminalTransport) *ContainerTerminal {
	child, cancel := context.WithCancel(ctx)
	frameReader, frameWriter := io.Pipe()
	outReader, outWriter := io.Pipe()
	t := &ContainerTerminal{transport: transport, ctx: child, cancel: cancel, output: outReader, frames: frameReader, done: make(chan struct{}), writeTimeout: 3 * time.Second}
	go transport.ReadFrames(frameWriter)
	go t.receive(outWriter)
	return t
}

func (t *ContainerTerminal) keepAlive() {
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-t.ctx.Done():
			t.Close() //nolint:errcheck // Close caches cleanup and physical outcome errors for the owner's next Close call.
			return
		case <-t.done:
			return
		case <-tick.C:
			if t.send(guestTerminalFrame{Type: "heartbeat"}) != nil {
				t.Close() //nolint:errcheck // Close records whether a guest exit was observed; transport failure alone cannot prove cancellation.
				return
			}
		}
	}
}

func (t *ContainerTerminal) receive(output *io.PipeWriter) {
	defer close(t.done)
	defer func() {
		t.waitErr = errors.Join(t.waitErr, t.frames.Close())
		// CloseWithError always returns nil and publishes the final receive error.
		output.CloseWithError(t.waitErr)
	}()
	scan := bufio.NewScanner(t.frames)
	scan.Buffer(make([]byte, 4096), 128<<10)
	outputOpen := true
	for scan.Scan() {
		var f guestTerminalFrame
		if err := json.Unmarshal(scan.Bytes(), &f); err != nil {
			t.waitErr = errors.Join(t.waitErr, fmt.Errorf("%w: invalid guest frame: %w", ErrOutcomeUnknown, err))
			return
		}
		switch f.Type {
		case "output":
			// A caller may close its output stream while we drain the final
			// exit frame. Do not treat that as a physical process result.
			if outputOpen {
				if _, err := output.Write(f.Data); err != nil {
					// Close deliberately releases a blocked reader so the exit
					// frame can still be drained. Other output failures survive.
					if !errors.Is(err, io.ErrClosedPipe) {
						t.waitErr = errors.Join(t.waitErr, fmt.Errorf("receive terminal output: %w", err))
					}
					outputOpen = false
				}
			}
		case "exit":
			t.recordExit(scan.Bytes(), f)
			return
		case "error":
			t.waitErr = errors.Join(t.waitErr, errors.New(f.Error))
			return
		default:
			t.waitErr = errors.Join(t.waitErr, ErrOutcomeUnknown)
			return
		}
	}
	t.waitErr = errors.Join(t.waitErr, ErrOutcomeUnknown, scan.Err())
}

func (t *ContainerTerminal) recordExit(data []byte, f guestTerminalFrame) {
	if f.Error != "" {
		t.waitErr = errors.Join(t.waitErr, errors.New(f.Error))
	}
	// Both zero values describe a clean exit. Require the peer to actually
	// report them, including on a close racing a terminal disconnect.
	var wire struct {
		Result struct {
			ExitCode  *int  `json:"exit_code"`
			Cancelled *bool `json:"cancelled"`
		} `json:"result"`
	}
	if err := json.Unmarshal(data, &wire); err != nil || f.Result == nil || wire.Result.ExitCode == nil || wire.Result.Cancelled == nil {
		t.waitErr = errors.Join(t.waitErr, ErrOutcomeUnknown, errors.New("incomplete guest exit"), err)
		return
	}
	t.result = *f.Result
}

func (t *ContainerTerminal) send(f guestTerminalFrame) error {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	select {
	case <-t.done:
		return io.ErrClosedPipe
	default:
	}
	data, err := json.Marshal(f)
	if err != nil {
		return err
	}
	data = append(data, '\n')
	return t.transport.WriteFrame(data, t.writeTimeout)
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
		outputErr := t.output.Close()
		select {
		case <-t.done:
		default:
			sendErr := t.send(guestTerminalFrame{Type: "close"})
			select {
			case <-t.done:
				// The observed exit resolves a concurrent close-send failure.
			case <-time.After(4 * time.Second):
				t.closeErr = errors.Join(ErrOutcomeUnknown, sendErr)
			}
		}
		transportErr := t.transport.Close()
		framesErr := t.frames.Close()
		<-t.done
		t.closeErr = errors.Join(t.closeErr, outputErr, transportErr, framesErr, t.waitErr)
	})
	return t.closeErr
}
