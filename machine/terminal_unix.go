//go:build darwin || linux

package machine

import (
	"errors"
	"io"
	"os"
	"syscall"
	"time"

	"github.com/creack/pty"
)

// startPTY starts p.cmd as a session leader attached to a new PTY. The
// session leader's process group is what p.killTree signals on cancellation.
func startPTY(p *preparedProcess, size TerminalSize) (terminalPTY, func() (ProcessResult, error), error) {
	start := time.Now().UTC()
	master, err := pty.StartWithSize(p.cmd, &pty.Winsize{Rows: size.Rows, Cols: size.Cols})
	if err != nil {
		return nil, nil, err
	}
	return unixPTY{master}, func() (ProcessResult, error) { return p.wait(start) }, nil
}

type unixPTY struct{ master *os.File }

func (u unixPTY) Read(p []byte) (int, error) {
	n, err := u.master.Read(p)
	if errors.Is(err, syscall.EIO) {
		err = io.EOF
	}
	return n, err
}

func (u unixPTY) Write(p []byte) (int, error) { return u.master.Write(p) }
func (u unixPTY) Close() error                { return u.master.Close() }

func (u unixPTY) Resize(size TerminalSize) error {
	return pty.Setsize(u.master, &pty.Winsize{Rows: size.Rows, Cols: size.Cols})
}
