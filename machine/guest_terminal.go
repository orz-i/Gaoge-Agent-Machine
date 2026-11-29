//go:build darwin || linux

package machine

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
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

// RunGuestTerminal is the private worker invoked inside a GAM guest. The
// control stream is not a shell protocol: the existing local PTY owns the
// process and its exit result. EOF or loss of the lease closes the PTY.
// The caller is a short-lived CLI worker with exclusive stdin/stdout.
func RunGuestTerminal(parent context.Context, input io.Reader, output io.Writer) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	frames := make(chan guestTerminalFrame, 1)
	go func() {
		defer close(frames)
		scan := bufio.NewScanner(input)
		scan.Buffer(make([]byte, 4096), 128<<10)
		for scan.Scan() {
			var f guestTerminalFrame
			if json.Unmarshal(scan.Bytes(), &f) != nil {
				return
			}
			select {
			case frames <- f:
			case <-ctx.Done():
				return
			}
		}
	}()
	var start guestTerminalFrame
	select {
	case f, ok := <-frames:
		if !ok {
			return io.EOF
		}
		start = f
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(5 * time.Second):
		return errors.New("guest terminal start timeout")
	}
	if start.Type != "start" || start.Command == nil {
		return errors.New("invalid terminal start")
	}
	enc := json.NewEncoder(output)
	m, err := OpenLocal(dockerWorkspacePath)
	if err != nil {
		_ = enc.Encode(guestTerminalFrame{Type: "error", Error: err.Error()})
		return err
	}
	defer m.Close()
	term, err := m.StartTerminal(ctx, *start.Command, start.Size)
	if err != nil {
		_ = enc.Encode(guestTerminalFrame{Type: "error", Error: err.Error()})
		return err
	}
	defer term.Close()
	base := time.Now()
	var active atomic.Int64
	inputQueue := make(chan []byte, 8)
	inputFault := make(chan error, 1)
	// Terminal writes may block when the program does not consume stdin.
	// The bounded input queue keeps heartbeat/close handling independent.
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case data := <-inputQueue:
				if _, err := term.Write(data); err != nil {
					cancel()
					return
				}
			}
		}
	}()
	go func() {
		defer cancel()
		for {
			select {
			case <-ctx.Done():
				return
			case f, ok := <-frames:
				if !ok {
					return
				}
				active.Store(time.Since(base).Nanoseconds())
				switch f.Type {
				case "heartbeat":
				case "input":
					if len(f.Data) > 16<<10 {
						inputFault <- errors.New("guest terminal input frame too large")
						return
					}
					select {
					case inputQueue <- f.Data:
					default:
						inputFault <- errors.New("guest terminal input queue full")
						return
					}
				case "resize":
					if term.Resize(f.Size) != nil {
						return
					}
				case "close":
					return
				default:
					return
				}
			}
		}
	}()
	go func() {
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if time.Since(base)-time.Duration(active.Load()) > guestTerminalLease {
					cancel()
					return
				}
			}
		}
	}()
	// Keep the output writer single-owned. A lost/blocked transport cannot
	// keep the worker or PTY alive beyond the lease.
	done := make(chan error, 1)
	go func() {
		buf := make([]byte, 16<<10)
		for {
			n, err := term.Read(buf)
			if n > 0 {
				if e := enc.Encode(guestTerminalFrame{Type: "output", Data: buf[:n]}); e != nil {
					done <- e
					return
				}
			}
			if err != nil {
				break
			}
		}
		result, err := term.Wait(context.Background())
		if err != nil {
			done <- err
			return
		}
		exit := guestTerminalFrame{Type: "exit", Result: &result}
		select {
		case err := <-inputFault:
			exit.Error = err.Error()
		default:
		}
		done <- enc.Encode(exit)
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		// Closing the existing PTY confirms the actual local process exit;
		// allow a healthy transport to deliver that original result.
		_ = term.Close()
		select {
		case err := <-done:
			return err
		case <-time.After(2 * time.Second):
			return ctx.Err()
		}
	}
}
