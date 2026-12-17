//go:build windows

package machine

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"

	"golang.org/x/sys/windows"
)

type osWSLCRunner struct {
	executable string
}

func newWSLCCommand(ctx context.Context, executable string, args []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW, HideWindow: true}
	return cmd
}

func (r *osWSLCRunner) Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	cmd := newWSLCCommand(ctx, r.executable, args)
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	if err == nil {
		return 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), nil
	}
	return -1, err
}

type wslcProcessTransport struct {
	*pipeProcessTransport
	cmd    *exec.Cmd
	exited chan struct{}

	closeOnce sync.Once
	closeErr  error
	waitErr   error
}

func (t *wslcProcessTransport) Close() error {
	t.closeOnce.Do(func() {
		stdinErr := t.stdin.Close()
		if errors.Is(stdinErr, os.ErrClosed) {
			stdinErr = nil
		}
		// Closing the pipe reader unblocks both ReadFrames and os/exec's
		// internal stdout copier immediately without violating StdoutPipe rules.
		stdoutErr := t.stdout.Close()
		var killErr error
		select {
		case <-t.exited:
			// Process already exited cleanly; avoid Windows TerminateProcess(ERROR_ACCESS_DENIED).
		default:
			if t.cmd.Process != nil {
				killErr = t.cmd.Process.Kill()
				if errors.Is(killErr, os.ErrProcessDone) {
					killErr = nil
				}
			}
			<-t.exited
		}
		waitErr := t.waitErr
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			waitErr = nil
		}
		// If the process finished cleanly while Kill raced with exit, discard the benign Kill error.
		if killErr != nil && waitErr == nil {
			killErr = nil
		}
		t.closeErr = errors.Join(stdinErr, stdoutErr, killErr, waitErr)
	})
	return t.closeErr
}

func (r *osWSLCRunner) StartInteractive(ctx context.Context, args []string) (containerTerminalTransport, error) {
	cmd := newWSLCCommand(ctx, r.executable, args)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdoutR, stdoutW := io.Pipe()
	cmd.Stdout = stdoutW
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, errors.Join(err, stdin.Close(), stdoutR.Close(), stdoutW.Close())
	}
	t := &wslcProcessTransport{
		cmd:                  cmd,
		pipeProcessTransport: &pipeProcessTransport{stdin: stdin, stdout: stdoutR},
		exited:               make(chan struct{}),
	}
	t.onTimeout = t.Close
	go func() {
		defer close(t.exited)
		t.waitErr = cmd.Wait()
		if closeErr := stdoutW.Close(); closeErr != nil && t.waitErr == nil {
			t.waitErr = closeErr
		}
	}()
	return t, nil
}
