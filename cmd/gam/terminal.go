package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/term"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

func interactiveTerminal(ctx context.Context, m *machine.Local, req machine.Command, stdin io.Reader, stdout io.Writer) error {
	input, ok := stdin.(*os.File)
	if !ok || !term.IsTerminal(int(input.Fd())) {
		return errors.New("tty requires an interactive terminal; use run for piped input")
	}
	fd := int(input.Fd())
	size := func() (machine.TerminalSize, error) {
		w, h, err := terminalWindowSize(fd)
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
	output, restoreOutput, err := prepareTerminalOutput(stdout)
	if err != nil {
		return err
	}
	defer restoreOutput()

	stopResize := notifyTerminalResize(func() {
		if s, err := size(); err == nil {
			_ = t.Resize(s)
		}
	})
	defer stopResize()

	inputCtx, cancelInput := context.WithCancel(ctx)
	inputDone := make(chan struct{})
	go func() { defer close(inputDone); pumpTerminalInput(inputCtx, input, t) }()
	defer func() {
		cancelInput()
		_ = t.Close()
		<-inputDone
	}()
	stop := context.AfterFunc(ctx, func() { _ = t.Close() })
	defer stop()
	_, copyErr := io.Copy(output, t)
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
