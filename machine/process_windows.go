package machine

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// GAM-16: local process start, process-tree cancellation and exit status on
// Windows. Every process runs in its own Job Object with KILL_ON_JOB_CLOSE;
// cancellation calls TerminateJobObject, which ends the whole tree.

// jobTerminatedExitCode is the exit code TerminateJobObject gives every
// process in the job when GAM cancels it. 0x47414D21 is ASCII "GAM!": it is
// positive as an int on every architecture and does not collide with NTSTATUS
// values (0xC0000000 and up) or common small exit codes. Cancelled requires
// both a delivered termination and this exit code, so a process that exits on
// its own with this value is still reported as a normal exit.
const jobTerminatedExitCode = 0x47414D21

// processPlatform holds the job handle. mu orders killTree after startTree has
// either assigned the process to the job or given up.
type processPlatform struct {
	mu  sync.Mutex
	job windows.Handle
}

// startTree starts p.cmd suspended, assigns it to a new job and only then lets
// it run, so no descendant can be created outside the job.
//
// os/exec closes the primary thread handle returned by CreateProcess, so the
// process is resumed by enumerating its threads with a Toolhelp snapshot and
// calling ResumeThread. A process created suspended has exactly one thread.
// This keeps exec.Cmd (pipes, WaitDelay, Cancel) and uses only documented
// APIs. The alternatives were ntdll's undocumented NtResumeProcess, or calling
// CreateProcess with PROC_THREAD_ATTRIBUTE_JOB_LIST directly, which would mean
// reimplementing exec.Cmd's handle inheritance and stream copying.
func (p *preparedProcess) startTree() error {
	job, err := newKillOnCloseJob()
	if err != nil {
		return err
	}
	p.cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_SUSPENDED | windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW,
	}
	p.platform.mu.Lock()
	if err = p.cmd.Start(); err != nil {
		p.platform.mu.Unlock()
		return errors.Join(err, windows.CloseHandle(job))
	}
	err = assignAndResume(job, uint32(p.cmd.Process.Pid))
	if err == nil {
		p.platform.job = job
	}
	p.platform.mu.Unlock()
	if err != nil {
		// Setup did not complete cleanly. Kill and reap the process so the
		// exec stream goroutines finish; Wait must not run under mu because
		// the context watcher may be blocked in killTree.
		killErr := p.cmd.Process.Kill()
		if errors.Is(killErr, os.ErrProcessDone) {
			killErr = nil
		}
		waitErr := p.cmd.Wait()
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			waitErr = nil // Reaping our terminated, suspended process normally reports an exit error.
		}
		return errors.Join(err, killErr, waitErr, windows.CloseHandle(job))
	}
	return nil
}

// killTree is exec.Cmd.Cancel: terminate every process in the job.
func (p *preparedProcess) killTree() error {
	p.platform.mu.Lock()
	defer p.platform.mu.Unlock()
	if p.platform.job == 0 {
		// startTree failed and is reaping the suspended process.
		return p.cmd.Process.Kill()
	}
	active, err := jobActiveProcesses(p.platform.job)
	if err != nil {
		return err
	}
	if active == 0 {
		return os.ErrProcessDone
	}
	if err = windows.TerminateJobObject(p.platform.job, jobTerminatedExitCode); err != nil {
		return fmt.Errorf("terminate job object: %w", err)
	}
	p.killDelivered.Store(true)
	return nil
}

// observeExit records the exit code and closes the job, which also ends any
// descendants still running after the leader exited (KILL_ON_JOB_CLOSE).
// Windows has no signals, so Signal stays empty. A cancelled process reports
// ExitCode -1 as on Unix, where a SIGKILLed process has no exit status.
func (platform *processPlatform) observeExit(state *os.ProcessState, result *ProcessResult, killDelivered *atomic.Bool) error {
	platform.mu.Lock()
	var err error
	if platform.job != 0 {
		err = windows.CloseHandle(platform.job)
		if err == nil {
			platform.job = 0
		}
	}
	platform.mu.Unlock()
	result.ExitCode = state.ExitCode()
	if killDelivered.Load() && uint32(state.ExitCode()) == jobTerminatedExitCode {
		result.Cancelled = true
		result.ExitCode = -1
	}
	return err
}

// newKillOnCloseJob creates an unnamed, non-inheritable job whose processes
// are terminated when the last handle to it is closed, including when GAM
// itself exits.
func newKillOnCloseJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, fmt.Errorf("create job object: %w", err)
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE},
	}
	if _, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		return 0, fmt.Errorf("configure job object: %w", errors.Join(err, windows.CloseHandle(job)))
	}
	return job, nil
}

func assignAndResume(job windows.Handle, pid uint32) (err error) {
	// exec.Cmd holds its own process handle until Wait, so pid cannot be reused.
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, pid)
	if err != nil {
		return fmt.Errorf("open process: %w", err)
	}
	defer func() { err = errors.Join(err, windows.CloseHandle(process)) }()
	if err = windows.AssignProcessToJobObject(job, process); err != nil {
		return fmt.Errorf("assign process to job object: %w", err)
	}
	return resumeProcess(pid)
}

// resumeProcess resumes every thread of a process created suspended.
func resumeProcess(pid uint32) (err error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return fmt.Errorf("snapshot threads: %w", err)
	}
	defer func() { err = errors.Join(err, windows.CloseHandle(snapshot)) }()
	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	resumed := 0
	for err = windows.Thread32First(snapshot, &entry); err == nil; err = windows.Thread32Next(snapshot, &entry) {
		if entry.OwnerProcessID != pid {
			continue
		}
		thread, openErr := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, entry.ThreadID)
		if openErr != nil {
			return fmt.Errorf("open thread: %w", openErr)
		}
		_, resumeErr := windows.ResumeThread(thread)
		resumeErr = errors.Join(resumeErr, windows.CloseHandle(thread))
		if resumeErr != nil {
			return fmt.Errorf("resume thread: %w", resumeErr)
		}
		resumed++
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return fmt.Errorf("enumerate threads: %w", err)
	}
	if resumed == 0 {
		return errors.New("resume process: no threads found")
	}
	return nil
}

// jobBasicAccounting is JOBOBJECT_BASIC_ACCOUNTING_INFORMATION, which
// golang.org/x/sys/windows does not define.
type jobBasicAccounting struct {
	TotalUserTime             int64
	TotalKernelTime           int64
	ThisPeriodTotalUserTime   int64
	ThisPeriodTotalKernelTime int64
	TotalPageFaultCount       uint32
	TotalProcesses            uint32
	ActiveProcesses           uint32
	TotalTerminatedProcesses  uint32
}

func jobActiveProcesses(job windows.Handle) (uint32, error) {
	var info jobBasicAccounting
	if err := windows.QueryInformationJobObject(job, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil); err != nil {
		return 0, fmt.Errorf("query job object: %w", err)
	}
	return info.ActiveProcesses, nil
}
