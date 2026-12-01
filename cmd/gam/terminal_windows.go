package main

import (
	"context"
	"io"
	"os"
)

// GAM-18 seam: the `gam tty` console on Windows (console input mode, window
// size polling in place of SIGWINCH, cancellable input in place of
// unix.Poll). Until then machine.Local.StartTerminal returns
// machine.ErrUnsupportedPlatform before either function is reached.

// notifyTerminalResize calls resize whenever the console window size
// changes, until stop is called.
func notifyTerminalResize(resize func()) (stop func()) {
	return func() {}
}

// pumpTerminalInput copies console input to dst until ctx is cancelled,
// input fails or dst fails; an idle console must not block cancellation.
func pumpTerminalInput(ctx context.Context, input *os.File, dst io.Writer) {}
