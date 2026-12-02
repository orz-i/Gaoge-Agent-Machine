package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"sync"

	"golang.org/x/term"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

func interactiveTerminal(ctx context.Context, m *machine.Local, req machine.Command, stdin io.Reader, stdout io.Writer) (err error) {
	input, ok := stdin.(*os.File)
	if !ok || !term.IsTerminal(int(input.Fd())) {
		return errors.New("tty requires an interactive terminal; use run for piped input")
	}
	fd := int(input.Fd())
	size := func() (machine.TerminalSize, error) { return interactiveTerminalSize(fd) }
	initial, err := size()
	if err != nil {
		return err
	}
	t, err := m.StartTerminal(ctx, req, initial)
	if err != nil {
		return err
	}
	var closeErr error
	closeTerminal := sync.OnceFunc(func() { closeErr = t.Close() })
	defer func() {
		closeTerminal()
		if closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close terminal: %w", closeErr))
		}
	}()
	raw, err := term.MakeRaw(fd)
	if err != nil {
		return err
	}
	defer func() {
		if restoreErr := term.Restore(fd, raw); restoreErr != nil {
			err = errors.Join(err, fmt.Errorf("restore terminal input: %w", restoreErr))
		}
	}()
	output, restoreOutput, err := prepareTerminalOutput(stdout)
	if err != nil {
		return err
	}
	defer func() {
		if restoreErr := restoreOutput(); restoreErr != nil {
			err = errors.Join(err, fmt.Errorf("restore terminal output: %w", restoreErr))
		}
	}()

	stopResize := notifyTerminalResize(func() {
		if ctx.Err() != nil {
			return
		}
		s, err := size()
		if err == nil {
			err = t.Resize(s)
		}
		if err != nil {
			// Resizing is advisory; leave the session usable after a transient failure.
			log.Printf("gam: resize terminal: %v", err)
		}
	})
	defer stopResize()
	return relayTerminal(ctx, t, input, output, closeTerminal)
}

func relayTerminal(ctx context.Context, t *machine.Terminal, input *os.File, output io.Writer, closeTerminal func()) error {
	inputCtx, cancelInput := context.WithCancel(ctx)
	inputDone := make(chan struct{})
	go func() { defer close(inputDone); pumpTerminalInput(inputCtx, input, t) }()
	defer func() {
		cancelInput()
		closeTerminal()
		<-inputDone
	}()
	stop := context.AfterFunc(ctx, closeTerminal)
	defer stop()
	_, copyErr := io.Copy(output, t)
	if copyErr != nil && (ctx.Err() == nil || !errors.Is(copyErr, os.ErrClosed)) {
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

func interactiveTerminalSize(fd int) (machine.TerminalSize, error) {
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
