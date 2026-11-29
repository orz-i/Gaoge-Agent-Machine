//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
	"golang.org/x/term"
)

func interactiveTerminal(ctx context.Context, m *machine.Local, req machine.Command, stdin io.Reader, stdout io.Writer) error {
	input, ok := stdin.(*os.File)
	if !ok || !term.IsTerminal(int(input.Fd())) {
		return errors.New("tty requires an interactive terminal; use run for piped input")
	}
	fd := int(input.Fd())
	size := func() (machine.TerminalSize, error) {
		w, h, err := term.GetSize(fd)
		if err != nil {
			return machine.TerminalSize{}, err
		}
		// Some pseudo-terminal hosts do not initialize a window size.
		if w == 0 {
			w = 80
		}
		if h == 0 {
			h = 24
		}
		if w < 0 || h < 0 || w > 65535 || h > 65535 {
			return machine.TerminalSize{}, errors.New("invalid terminal dimensions")
		}
		return machine.TerminalSize{Rows: uint16(h), Cols: uint16(w)}, nil
	}
	initial, err := size()
	if err != nil {
		return err
	}
	t, err := m.StartTerminal(ctx, req, initial)
	if err != nil {
		return err
	}
	defer t.Close()
	raw, err := term.MakeRaw(fd)
	if err != nil {
		return err
	}
	defer term.Restore(fd, raw)

	resized := make(chan os.Signal, 1)
	finished := make(chan struct{})
	signal.Notify(resized, syscall.SIGWINCH)
	defer signal.Stop(resized)
	defer close(finished)
	go func() {
		for {
			select {
			case <-finished:
				return
			case <-resized:
				if s, err := size(); err == nil {
					_ = t.Resize(s)
				}
			}
		}
	}()

	// This is the top-level CLI session; input copying ends when the
	// interactive program exits, or the CLI process releases its stdin.
	go func() { _, _ = io.Copy(t, input) }()
	stop := context.AfterFunc(ctx, func() { _ = t.Close() })
	defer stop()
	_, copyErr := io.Copy(stdout, t)
	if copyErr != nil && ctx.Err() == nil {
		return copyErr
	}
	result, err := t.Wait(context.Background())
	if err != nil {
		return err
	}
	if result.ExitCode == 0 {
		return nil
	}
	if result.ExitCode < 0 {
		return fmt.Errorf("terminal process terminated: %s", result.Signal)
	}
	return exitStatus(result.ExitCode)
}
