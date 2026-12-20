package machine

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"
)

const desktopMessageLimit = 64 << 10

type desktopOptions struct {
	width  int
	height int
}

type desktopPTY struct {
	term            *ContainerTerminal
	mu              sync.Mutex
	nextID          uint64
	closed          bool
	closeErr        error
	lines           chan desktopLine
	stopRead        chan struct{}
	stopOnce        sync.Once
	cancelTransport context.CancelFunc
}

type desktopLine struct {
	text string
	err  error
}

type desktopTerminalStart func(context.Context, string, Command, TerminalSize) (*ContainerTerminal, error)

func desktopWorkerCommand(opts desktopOptions, app, nonce string) Command {
	return Command{Args: []string{
		"/usr/bin/env", "-i", "PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8",
		"/usr/local/bin/node", "-e", desktopGuestWorker,
		fmt.Sprint(opts.width), fmt.Sprint(opts.height), app, nonce,
	}}
}

func startDesktopWorker(ctx context.Context, id string, cmd Command, startTerminal desktopTerminalStart, ready func(*desktopPTY, context.Context) error) (*desktopPTY, error) {
	// Startup is cancellable, but once ready the desktop owns its transport.
	// Parent expiry requests a graceful close before cancelling the PTY.
	startupCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	transportCtx, cancelTransport := context.WithCancel(context.WithoutCancel(ctx))
	stopStartup := context.AfterFunc(startupCtx, cancelTransport)
	defer stopStartup()
	term, err := startTerminal(transportCtx, id, cmd, TerminalSize{Rows: 24, Cols: 80})
	if err != nil {
		cancelTransport()
		return nil, fmt.Errorf("start desktop guest worker: %w", err)
	}
	s := &desktopPTY{
		term: term, cancelTransport: cancelTransport,
		lines: make(chan desktopLine, 16), stopRead: make(chan struct{}),
	}
	go s.readOutput()
	if err := ready(s, startupCtx); err != nil {
		return nil, s.rollback(err)
	}
	if !stopStartup() || startupCtx.Err() != nil {
		err := startupCtx.Err()
		if err == nil {
			err = context.Canceled
		}
		return nil, s.rollback(err)
	}
	return s, nil
}

func (s *desktopPTY) rollback(cause error) error {
	if err := s.finishLocked(nil); err != nil {
		return errors.Join(cause, &DesktopCleanupError{Err: err})
	}
	return cause
}

func (s *desktopPTY) readOutput() {
	defer close(s.lines)
	scanner := bufio.NewScanner(s.term)
	scanner.Buffer(make([]byte, 4096), desktopMessageLimit)
	for scanner.Scan() {
		line := scanner.Text()
		select {
		case s.lines <- desktopLine{text: line}:
		case <-s.stopRead:
			return
		}
	}
	err := scanner.Err()
	if err == nil {
		err = io.EOF
	}
	select {
	case s.lines <- desktopLine{err: err}:
	case <-s.stopRead:
	}
}

func (s *desktopPTY) readLine(ctx context.Context) (string, error) {
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case line, ok := <-s.lines:
		if !ok {
			return "", io.EOF
		}
		return line.text, line.err
	}
}

func (s *desktopPTY) finishLocked(err error) error {
	if s.closed {
		return s.closeErr
	}
	s.closed = true
	s.closeErr = s.finish(err)
	return s.closeErr
}

func (s *desktopPTY) finish(err error) error {
	s.stopOnce.Do(func() { close(s.stopRead) })
	defer s.cancelTransport()
	return errors.Join(err, s.term.Close())
}

func (s *desktopPTY) waitExit(ctx context.Context) error {
	result, err := s.term.Wait(ctx)
	if err != nil {
		return err
	}
	if result.ExitCode != 0 || result.Cancelled || result.Signal != "" {
		return fmt.Errorf("desktop worker exited with status %d (cancelled=%t signal=%s)", result.ExitCode, result.Cancelled, result.Signal)
	}
	return nil
}
