package machine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// GAM-18: local pseudo-terminal on Windows (ConPTY).
//
// os/exec cannot attach a pseudoconsole, so startPTY creates the process
// itself with PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE. The process starts
// suspended inside its own Job Object (KILL_ON_JOB_CLOSE), so cancellation
// and reclaim terminate the whole tree. Job creation and the termination exit
// code are shared with GAM-16 (process_windows.go), so a cancelled terminal
// reports the same result as a cancelled Run.

func startPTY(p *preparedProcess, size TerminalSize) (terminalPTY, func() (ProcessResult, error), error) {
	coord, err := conptySize(size)
	if err != nil {
		return nil, nil, err
	}
	command, err := prepareConptyCommand(p.cmd)
	if err != nil {
		return nil, nil, err
	}
	t, err := newConPTY(coord)
	if err != nil {
		return nil, nil, err
	}
	start := time.Now().UTC()
	job, proc, err := startConptyProcess(t.console, command.app, command.line, command.env, command.dir)
	if err != nil {
		return nil, nil, errors.Join(fmt.Errorf("start terminal process: %w", err), t.Close())
	}
	// Terminate the tree when the caller cancels or the Machine closes.
	// terminate records delivery while it holds the job lock, which the
	// waiter takes in job.close() before it reads killDelivered.
	stopKill := context.AfterFunc(p.ctx, func() { job.terminate(proc, &p.killDelivered) })
	return t, func() (ProcessResult, error) {
		return waitConptyProcess(p, t, job, proc, start, stopKill)
	}, nil
}

type conptyCommand struct {
	app, line, env, dir *uint16
}

func prepareConptyCommand(cmd *exec.Cmd) (conptyCommand, error) {
	var command conptyCommand
	if cmd.Err != nil {
		return command, cmd.Err
	}
	app, err := conptyApplicationName(cmd.Path, cmd.Dir)
	if err != nil {
		return command, err
	}
	command.app, err = windows.UTF16PtrFromString(app)
	if err != nil {
		return command, err
	}
	command.line, err = windows.UTF16PtrFromString(windows.ComposeCommandLine(cmd.Args))
	if err != nil {
		return command, err
	}
	command.dir, err = windows.UTF16PtrFromString(cmd.Dir)
	if err != nil {
		return command, err
	}
	command.env, err = conptyEnvBlock(cmd.Environ())
	return command, err
}

func newConPTY(coord windows.Coord) (*conPTY, error) {
	// The pseudoconsole duplicates its pipe ends, so ours are closed right
	// after creation; otherwise output would never reach EOF.
	var inRead, inWrite, outRead, outWrite windows.Handle
	if err := windows.CreatePipe(&inRead, &inWrite, nil, 0); err != nil {
		return nil, fmt.Errorf("create pseudoconsole input: %w", err)
	}
	if err := windows.CreatePipe(&outRead, &outWrite, nil, 0); err != nil {
		return nil, errors.Join(fmt.Errorf("create pseudoconsole output: %w", err), windows.CloseHandle(inRead), windows.CloseHandle(inWrite))
	}
	var console windows.Handle
	err := windows.CreatePseudoConsole(coord, inRead, outWrite, 0, &console)
	pipeErr := errors.Join(windows.CloseHandle(inRead), windows.CloseHandle(outWrite))
	if err != nil {
		return nil, errors.Join(fmt.Errorf("create pseudoconsole: %w", err), pipeErr, windows.CloseHandle(inWrite), windows.CloseHandle(outRead))
	}
	t := &conPTY{
		in:      os.NewFile(uintptr(inWrite), "conpty-input"),
		out:     os.NewFile(uintptr(outRead), "conpty-output"),
		console: console,
	}
	if pipeErr != nil {
		return nil, errors.Join(fmt.Errorf("close pseudoconsole pipe ends: %w", pipeErr), t.Close())
	}
	return t, nil
}

func waitConptyProcess(p *preparedProcess, t *conPTY, job *conptyJob, proc windows.Handle, start time.Time, stopKill func() bool) (result ProcessResult, err error) {
	defer func() { err = errors.Join(err, windows.CloseHandle(proc)) }()
	_, waitErr := windows.WaitForSingleObject(proc, windows.INFINITE)
	result = ProcessResult{StartedAt: start, FinishedAt: time.Now().UTC(), ExitCode: -1}
	stopKill()
	// Closing the job kills descendants still attached to the session.
	jobErr := job.close()
	// Closing the pseudoconsole flushes its final output and ends the
	// output pipe, so Read drains and then returns io.EOF. It may block
	// until output is drained or the PTY is closed.
	go t.closeConsole()
	if waitErr != nil {
		return result, errors.Join(fmt.Errorf("wait terminal process: %w", waitErr), jobErr)
	}
	var code uint32
	if err := windows.GetExitCodeProcess(proc, &code); err != nil {
		return result, errors.Join(fmt.Errorf("terminal exit status: %w", err), jobErr)
	}
	result.ExitCode = int(code)
	if p.killDelivered.Load() && code == jobTerminatedExitCode {
		result.Cancelled = true
		result.ExitCode = -1
	}
	return result, jobErr
}

// startConptyProcess creates the command attached to console, suspended,
// assigns it to a new kill-on-close job and resumes it.
func startConptyProcess(console windows.Handle, argv0, cmdline, env, dir *uint16) (*conptyJob, windows.Handle, error) {
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return nil, 0, err
	}
	defer attrs.Delete()
	// The attribute value is the HPCON itself, not a pointer to it.
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, *(*unsafe.Pointer)(unsafe.Pointer(&console)), unsafe.Sizeof(console)); err != nil {
		return nil, 0, err
	}
	job, err := newConptyJob()
	if err != nil {
		return nil, 0, err
	}
	si := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(si))
	// Null standard handles make the child use the pseudoconsole even when
	// this process has redirected stdio.
	si.Flags = windows.STARTF_USESTDHANDLES
	var pi windows.ProcessInformation
	flags := uint32(windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_UNICODE_ENVIRONMENT | windows.CREATE_SUSPENDED)
	if err := createWithCtrlC(func() error {
		return windows.CreateProcess(argv0, cmdline, nil, nil, false, flags, env, dir, &si.StartupInfo, &pi)
	}); err != nil {
		// Restoring the parent's Ctrl+C state can fail after creation. The
		// suspended child must still be terminated before returning an error.
		if pi.Process != 0 {
			return nil, 0, errors.Join(err, windows.TerminateProcess(pi.Process, jobTerminatedExitCode), windows.CloseHandle(pi.Process), windows.CloseHandle(pi.Thread), job.close())
		}
		return nil, 0, errors.Join(err, job.close())
	}
	defer windows.CloseHandle(pi.Thread) //nolint:errcheck // The thread handle is only a startup reference; the job and process handles own the running workload.
	if err := windows.AssignProcessToJobObject(job.handle, pi.Process); err != nil {
		return nil, 0, errors.Join(fmt.Errorf("assign job: %w", err), windows.TerminateProcess(pi.Process, jobTerminatedExitCode), windows.CloseHandle(pi.Process), job.close())
	}
	if _, err := windows.ResumeThread(pi.Thread); err != nil {
		return nil, 0, errors.Join(fmt.Errorf("resume process: %w", err), job.close(), windows.CloseHandle(pi.Process))
	}
	return job, pi.Process, nil
}

var (
	procSetConsoleCtrlHandler = windows.NewLazySystemDLL("kernel32.dll").NewProc("SetConsoleCtrlHandler")
	// ctrlCState serializes changes to this process's inheritable Ctrl+C
	// state.
	ctrlCState sync.Mutex
)

// consoleIgnoreCtrlC is the RTL_USER_PROCESS_PARAMETERS.ConsoleFlags bit
// that SetConsoleCtrlHandler(NULL, TRUE) sets.
const consoleIgnoreCtrlC = 1

// ignoresCtrlC reports whether this process ignores Ctrl+C, a state child
// processes inherit.
func ignoresCtrlC() bool {
	return windows.RtlGetCurrentPeb().ProcessParameters.ConsoleFlags&consoleIgnoreCtrlC != 0
}

// createWithCtrlC runs create, a CreateProcess call, so that the new
// process handles Ctrl+C. A process started with CREATE_NEW_PROCESS_GROUP,
// or by a parent that ignores Ctrl+C, passes the ignore flag on to every
// child, and a terminal program would then never see the Ctrl+C typed into
// its pseudoconsole. The flag is cleared only around the call and restored.
func createWithCtrlC(create func() error) (err error) {
	ctrlCState.Lock()
	defer ctrlCState.Unlock()
	if !ignoresCtrlC() {
		return create()
	}
	// Best effort: without the change the child still starts, as before.
	if clearErr := setConsoleCtrlCIgnored(false); clearErr == nil {
		defer func() { err = errors.Join(err, setConsoleCtrlCIgnored(true)) }()
	}
	return create()
}

func setConsoleCtrlCIgnored(ignored bool) error {
	flag := uintptr(0)
	if ignored {
		flag = 1
	}
	if r, _, err := procSetConsoleCtrlHandler.Call(0, flag); r == 0 {
		return err
	}
	return nil
}

// conptyApplicationName resolves path as exec.Cmd.Start and os.StartProcess
// do for Run: a relative name is joined to dir (the workspace directory), and
// a name without an executable extension is looked up with PATHEXT.
// CreateProcess would resolve a relative lpApplicationName against GAM's own
// working directory and never add an extension. Base names were already
// resolved through PATH by exec.Command.
func conptyApplicationName(path, dir string) (string, error) {
	rooted := filepath.VolumeName(path) != "" || (path != "" && os.IsPathSeparator(path[0]))
	if dir != "" && !rooted {
		path = filepath.Join(dir, path)
	}
	return exec.LookPath(path)
}

func conptySize(size TerminalSize) (windows.Coord, error) {
	if size.Rows > 0x7fff || size.Cols > 0x7fff {
		return windows.Coord{}, errors.New("terminal size exceeds 32767")
	}
	return windows.Coord{X: int16(size.Cols), Y: int16(size.Rows)}, nil
}

// conptyEnvBlock encodes env as a CREATE_UNICODE_ENVIRONMENT block.
func conptyEnvBlock(env []string) (*uint16, error) {
	var block []uint16
	for _, kv := range env {
		s, err := windows.UTF16FromString(kv)
		if err != nil {
			return nil, fmt.Errorf("environment: %w", err)
		}
		block = append(block, s...)
	}
	if len(block) == 0 {
		block = append(block, 0)
	}
	block = append(block, 0)
	return &block[0], nil
}

// conPTY is the host side of a pseudoconsole: the write end of its input
// pipe and the read end of its output pipe.
type conPTY struct {
	in, out *os.File

	mu      sync.Mutex
	console windows.Handle // zero once the pseudoconsole is released
	closed  bool

	consoleOnce sync.Once
	closeOnce   sync.Once
	closeErr    error
}

// Read maps the end of the output pipe to io.EOF, like EIO on a Unix master.
func (c *conPTY) Read(p []byte) (int, error) {
	n, err := c.out.Read(p)
	if errors.Is(err, windows.ERROR_BROKEN_PIPE) {
		err = io.EOF
	}
	return n, err
}

func (c *conPTY) Write(p []byte) (int, error) { return c.in.Write(p) }

// Resize is a no-op once the process has exited and the pseudoconsole was
// released, as resizing an exited Unix PTY still succeeds.
func (c *conPTY) Resize(size TerminalSize) error {
	coord, err := conptySize(size)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return os.ErrClosed
	}
	if c.console == 0 {
		return nil
	}
	return windows.ResizePseudoConsole(c.console, coord)
}

// closeConsole releases the pseudoconsole once; concurrent callers wait for
// it. ClosePseudoConsole can block until its final output is read or the
// output pipe is closed.
func (c *conPTY) closeConsole() {
	c.consoleOnce.Do(func() {
		c.mu.Lock()
		h := c.console
		c.console = 0
		c.mu.Unlock()
		windows.ClosePseudoConsole(h)
	})
}

// Close closes the output pipe first so a pending ClosePseudoConsole cannot
// block on undrained output, then releases the pseudoconsole.
func (c *conPTY) Close() error {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		c.mu.Unlock()
		c.closeErr = errors.Join(c.out.Close(), c.in.Close())
		c.closeConsole()
	})
	return c.closeErr
}

// conptyJob is a kill-on-close Job Object holding the terminal process tree.
type conptyJob struct {
	mu       sync.Mutex
	handle   windows.Handle
	closeErr error
}

func newConptyJob() (*conptyJob, error) {
	h, err := newKillOnCloseJob()
	if err != nil {
		return nil, err
	}
	return &conptyJob{handle: h}, nil
}

// terminate kills the tree unless proc has already exited. A delivered
// termination is recorded in delivered before j.mu is released, so a waiter
// that has passed close() always observes it.
func (j *conptyJob) terminate(proc windows.Handle, delivered *atomic.Bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.handle == 0 {
		return
	}
	if ev, err := windows.WaitForSingleObject(proc, 0); err == nil && ev == windows.WAIT_OBJECT_0 {
		return
	}
	if windows.TerminateJobObject(j.handle, jobTerminatedExitCode) == nil {
		delivered.Store(true)
	}
}

// close releases the job, which terminates any process still in it.
func (j *conptyJob) close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.handle != 0 {
		j.closeErr = windows.CloseHandle(j.handle)
		j.handle = 0
	}
	return j.closeErr
}
