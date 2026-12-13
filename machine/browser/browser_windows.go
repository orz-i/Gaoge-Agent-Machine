package browser

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"

	"github.com/orz-i/Gaoge-Agent-Machine/machine/internal/winprocess"
)

// browserExecutable reports whether the regular file at path may be run.
// Windows has no execute bit; Chrome and Edge are .exe images.
func browserExecutable(path string, info os.FileInfo) bool {
	return strings.EqualFold(filepath.Ext(path), ".exe")
}

// profileBusy reports a profile removal error caused by a late writer or a
// Chromium child process that still holds a file open.
func profileBusy(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_DIR_NOT_EMPTY) || errors.Is(err, windows.ERROR_ACCESS_DENIED)
}

// browserProcess holds a kill-on-close Job Object for the browser process.
// Windows has no parent-death signal: without the job, a gam serve ended by
// TerminateProcess (Task Manager, Stop-ScheduledTask) would leave the
// headless browser running. The process is assigned after chromedp starts
// it; helper processes started earlier exit when the browser process does.
type browserProcess struct{ job windows.Handle }

func bindBrowserProcess(p *os.Process) (browserProcess, error) {
	if p == nil {
		return browserProcess{}, errors.New("browser process unavailable")
	}
	job, err := winprocess.NewKillOnCloseJob()
	if err != nil {
		return browserProcess{}, err
	}
	// chromedp holds its own process handle until Wait, so the PID is live.
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(p.Pid))
	if err == nil {
		err = errors.Join(windows.AssignProcessToJobObject(job, h), windows.CloseHandle(h))
	}
	if err != nil {
		return browserProcess{}, errors.Join(fmt.Errorf("assign browser to job object: %w", err), windows.CloseHandle(job))
	}
	return browserProcess{job: job}, nil
}

// close ends anything still in the job after the browser was asked to exit.
func (b browserProcess) close() error {
	if b.job != 0 {
		return windows.CloseHandle(b.job)
	}
	return nil
}
