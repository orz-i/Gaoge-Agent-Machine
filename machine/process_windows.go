package machine

import (
	"fmt"
	"os"
)

// GAM-16 seam: local process start, process-tree cancellation and exit
// status on Windows (Job Object with KILL_ON_JOB_CLOSE, TerminateJobObject).
// processPlatform is the place for per-process OS state such as the job handle.
type processPlatform struct{}

// startTree must start p.cmd so that killTree can terminate the whole tree.
func (p *preparedProcess) startTree() error {
	return fmt.Errorf("windows: %w", ErrUnsupportedPlatform)
}

// killTree is exec.Cmd.Cancel. It must set p.killDelivered once termination
// was requested and return os.ErrProcessDone if the tree already exited.
func (p *preparedProcess) killTree() error {
	return fmt.Errorf("terminate local process tree: %w", ErrUnsupportedPlatform)
}

// observeExit fills ExitCode, Signal and Cancelled from the observed exit.
func (p *preparedProcess) observeExit(state *os.ProcessState, result *ProcessResult) {
	result.ExitCode = state.ExitCode()
}
