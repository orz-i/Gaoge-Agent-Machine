package machine

import "fmt"

// GAM-18 seam: local pseudo-terminal on Windows (ConPTY via
// CreatePseudoConsole, resize, close and reclaim).
//
// startPTY starts the prepared command attached to a new pseudo-terminal of
// the given size. p.cmd carries the resolved Path, Args and Dir; p.ctx ends
// when the caller cancels or the Machine closes, and the process tree must
// then be terminated (setting p.killDelivered). The returned wait blocks until
// exit and reports the result (StartedAt set); the caller calls p.release.
func startPTY(p *preparedProcess, size TerminalSize) (terminalPTY, func() (ProcessResult, error), error) {
	return nil, nil, fmt.Errorf("start local terminal: %w", ErrUnsupportedPlatform)
}
