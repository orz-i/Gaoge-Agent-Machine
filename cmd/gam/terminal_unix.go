//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// terminalWindowSize reports the size of the terminal on fd.
func terminalWindowSize(fd int) (width, height int, err error) { return term.GetSize(fd) }

// prepareTerminalOutput has nothing to enable: a Unix terminal interprets
// escape sequences already.
func prepareTerminalOutput(stdout io.Writer) (out io.Writer, restore func() error, err error) {
	return stdout, func() error { return nil }, nil
}

// notifyTerminalResize calls resize on every SIGWINCH until stop is called.
func notifyTerminalResize(resize func()) (stop func()) {
	resized := make(chan os.Signal, 1)
	finished := make(chan struct{})
	exited := make(chan struct{})
	signal.Notify(resized, syscall.SIGWINCH)
	go func() {
		defer close(exited)
		for {
			select {
			case <-finished:
				return
			case <-resized:
				resize()
			}
		}
	}()
	return func() {
		signal.Stop(resized)
		close(finished)
		<-exited
	}
}

// The CLI exclusively owns stdin while in raw mode. Poll allows an idle
// input source to wake on cancellation without closing the user's terminal.
func pumpTerminalInput(ctx context.Context, input *os.File, dst io.Writer) {
	fd := int32(input.Fd())
	buf := make([]byte, 4096)
	for ctx.Err() == nil {
		fds := []unix.PollFd{{Fd: fd, Events: unix.POLLIN}}
		n, err := unix.Poll(fds, 50)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return
		}
		if n == 0 {
			continue
		}
		if fds[0].Revents&unix.POLLIN == 0 {
			return
		}
		n, err = input.Read(buf)
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}
