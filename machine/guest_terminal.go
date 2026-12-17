package machine

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync/atomic"
	"time"
)

const guestTerminalLease = 15 * time.Second

type guestTerminalFrame struct {
	Type    string         `json:"type"`
	Command *Command       `json:"command,omitempty"`
	Size    TerminalSize   `json:"size,omitempty"`
	Data    []byte         `json:"data,omitempty"`
	Result  *ProcessResult `json:"result,omitempty"`
	Error   string         `json:"error,omitempty"`
}

type guestTerminalMessage struct {
	frame guestTerminalFrame
	err   error
}

// RunGuestTerminal is the private worker invoked inside a GAM guest. The
// control stream is not a shell protocol: the existing local PTY owns the
// process and its exit result. EOF or loss of the lease closes the PTY.
// The caller is a short-lived CLI worker with exclusive stdin/stdout.
func RunGuestTerminal(parent context.Context, input io.Reader, output io.Writer) (err error) {
	return RunGuestTerminalInWorkspace(parent, dockerWorkspacePath, input, output)
}

func RunGuestTerminalInWorkspace(parent context.Context, workspace string, input io.Reader, output io.Writer) (err error) {
	if workspace == "" {
		return errors.New("workspace is required")
	}
	if err := applyGuestNoNewPrivs(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	frames := make(chan guestTerminalMessage, 1)
	go readGuestTerminalFrames(ctx, input, frames)
	start, err := awaitGuestTerminalStart(ctx, frames)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(output)
	m, err := OpenLocal(workspace)
	if err != nil {
		return reportGuestTerminalError(enc, err)
	}
	defer func() { err = errors.Join(err, m.Close()) }()
	term, err := m.StartTerminal(ctx, *start.Command, start.Size)
	if err != nil {
		return reportGuestTerminalError(enc, err)
	}
	return serveGuestTerminal(ctx, term, frames, enc)
}

func reportGuestTerminalError(enc *json.Encoder, err error) error {
	return errors.Join(err, enc.Encode(guestTerminalFrame{Type: "error", Error: err.Error()}))
}

func readGuestTerminalFrames(ctx context.Context, input io.Reader, frames chan<- guestTerminalMessage) {
	defer close(frames)
	scan := bufio.NewScanner(input)
	scan.Buffer(make([]byte, 4096), 128<<10)
	for scan.Scan() {
		var f guestTerminalFrame
		err := json.Unmarshal(scan.Bytes(), &f)
		select {
		case frames <- guestTerminalMessage{frame: f, err: err}:
		case <-ctx.Done():
			return
		}
		if err != nil {
			return
		}
	}
	if err := scan.Err(); err != nil {
		select {
		case frames <- guestTerminalMessage{err: err}:
		case <-ctx.Done():
		}
	}
}

func awaitGuestTerminalStart(ctx context.Context, frames <-chan guestTerminalMessage) (guestTerminalFrame, error) {
	select {
	case message, ok := <-frames:
		if !ok {
			return guestTerminalFrame{}, io.EOF
		}
		if message.err != nil {
			return guestTerminalFrame{}, message.err
		}
		if message.frame.Type != "start" || message.frame.Command == nil {
			return guestTerminalFrame{}, errors.New("invalid terminal start")
		}
		return message.frame, nil
	case <-ctx.Done():
		return guestTerminalFrame{}, ctx.Err()
	case <-time.After(5 * time.Second):
		return guestTerminalFrame{}, errors.New("guest terminal start timeout")
	}
}

func serveGuestTerminal(parent context.Context, term *Terminal, frames <-chan guestTerminalMessage, enc *json.Encoder) (err error) {
	ctx, cancel := context.WithCancelCause(parent)
	defer cancel(nil)
	defer func() { err = errors.Join(err, term.Close()) }()
	base := time.Now()
	var active atomic.Int64
	inputQueue := make(chan []byte, 8)
	// Terminal writes may block when the program does not consume stdin.
	// The bounded input queue keeps heartbeat/close handling independent.
	go func() {
		if err := writeGuestTerminalInput(ctx, term, inputQueue); err != nil {
			cancel(err)
		}
	}()
	go func() {
		cancel(controlGuestTerminal(ctx, term, frames, inputQueue, base, &active))
	}()
	go watchGuestTerminalLease(ctx, cancel, base, &active)
	// Keep the output writer single-owned. A lost/blocked transport cannot
	// keep the worker or PTY alive beyond the lease.
	done := make(chan error, 1)
	go func() { done <- writeGuestTerminalOutput(ctx, cancel, term, enc) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		// Closing the existing PTY confirms the actual local process exit;
		// allow a healthy transport to deliver that original result.
		term.closeResource()
		<-term.done
		select {
		case err := <-done:
			return err
		case <-time.After(2 * time.Second):
			return errors.Join(ctx.Err(), guestTerminalFault(ctx))
		}
	}
}

func writeGuestTerminalInput(ctx context.Context, term *Terminal, queue <-chan []byte) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case data := <-queue:
			n, err := term.Write(data)
			if err != nil {
				return fmt.Errorf("write guest terminal input: %w", err)
			}
			if n != len(data) {
				return io.ErrShortWrite
			}
		}
	}
}

func controlGuestTerminal(ctx context.Context, term *Terminal, frames <-chan guestTerminalMessage, queue chan<- []byte, base time.Time, active *atomic.Int64) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case message, ok := <-frames:
			if !ok {
				return nil
			}
			if message.err != nil {
				return message.err
			}
			active.Store(time.Since(base).Nanoseconds())
			switch f := message.frame; f.Type {
			case "heartbeat":
			case "input":
				if err := queueGuestTerminalInput(queue, f.Data); err != nil {
					return err
				}
			case "resize":
				if err := term.Resize(f.Size); err != nil {
					return fmt.Errorf("resize guest terminal: %w", err)
				}
			case "close":
				return nil
			default:
				return errors.New("invalid guest terminal control frame")
			}
		}
	}
}

func queueGuestTerminalInput(queue chan<- []byte, data []byte) error {
	if len(data) > 16<<10 {
		return errors.New("guest terminal input frame too large")
	}
	select {
	case queue <- data:
		return nil
	default:
		return errors.New("guest terminal input queue full")
	}
}

func watchGuestTerminalLease(ctx context.Context, cancel context.CancelCauseFunc, base time.Time, active *atomic.Int64) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if time.Since(base)-time.Duration(active.Load()) > guestTerminalLease {
				cancel(nil)
				return
			}
		}
	}
}

func guestTerminalFault(ctx context.Context) error {
	if cause := context.Cause(ctx); !errors.Is(cause, ctx.Err()) {
		return cause
	}
	return nil
}

func guestTerminalReadError(ctx context.Context, err error) error {
	if errors.Is(err, io.EOF) || (ctx.Err() != nil && errors.Is(err, os.ErrClosed)) {
		return nil
	}
	return err
}

func writeGuestTerminalOutput(ctx context.Context, cancel context.CancelCauseFunc, term *Terminal, enc *json.Encoder) error {
	buf := make([]byte, 16<<10)
	var readErr error
	for {
		n, err := term.Read(buf)
		if n > 0 {
			if encodeErr := enc.Encode(guestTerminalFrame{Type: "output", Data: buf[:n]}); encodeErr != nil {
				return errors.Join(encodeErr, guestTerminalReadError(ctx, err), guestTerminalFault(ctx))
			}
		}
		if err != nil {
			readErr = err
			break
		}
	}
	readErr = guestTerminalReadError(ctx, readErr)
	if readErr != nil {
		// An unexpected read failure must also release a still-running
		// process before waiting for its actual exit result.
		cancel(nil)
	}
	result, waitErr := term.Wait(context.Background())
	fault := errors.Join(readErr, waitErr, guestTerminalFault(ctx))
	if waitErr != nil {
		return fault
	}
	exit := guestTerminalFrame{Type: "exit", Result: &result}
	if fault != nil {
		exit.Error = fault.Error()
	}
	return errors.Join(fault, enc.Encode(exit))
}
