//go:build windows

package main

import (
	"io"
	"os"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	consoleKernel32           = windows.NewLazySystemDLL("kernel32.dll")
	procGetConsoleProcessList = consoleKernel32.NewProc("GetConsoleProcessList")
	procFreeConsole           = consoleKernel32.NewProc("FreeConsole")
)

var (
	detachedStdFilesMu sync.Mutex
	detachedStdFiles   []*os.File
)

type detachableStdFile struct {
	standardID uint32
	osFile     **os.File
	writer     *io.Writer
}

func ownsDedicatedConsole() bool {
	var pids [2]uint32
	count, _, _ := procGetConsoleProcessList.Call( //nolint:errcheck // GetConsoleProcessList's count distinguishes failure, ownership, and a short buffer.
		uintptr(unsafe.Pointer(&pids[0])), uintptr(len(pids)),
	)
	return count == 1 && pids[0] == uint32(os.Getpid())
}

func isConsoleStandardHandle(standardID uint32, file *os.File) bool {
	if file == nil {
		return false
	}
	h, err := windows.GetStdHandle(standardID)
	if err != nil || h == 0 || h == windows.InvalidHandle || h != windows.Handle(file.Fd()) {
		return false
	}
	var mode uint32
	return windows.GetConsoleMode(h, &mode) == nil
}

func openDetachedStdFile(standardID uint32) (*os.File, error) {
	flags := os.O_WRONLY
	if standardID == windows.STD_INPUT_HANDLE {
		flags = os.O_RDONLY
	}
	return os.OpenFile(os.DevNull, flags, 0)
}

func closeDetachedCandidates(files []*os.File) {
	for _, file := range files {
		if err := file.Close(); err != nil {
			continue
		}
	}
}

func replaceDetachedStdFile(stream detachableStdFile, file *os.File) {
	detachedStdFilesMu.Lock()
	defer detachedStdFilesMu.Unlock()
	detachedStdFiles = append(detachedStdFiles, *stream.osFile)
	*stream.osFile = file
	if stream.writer != nil {
		*stream.writer = file
	}
	if err := windows.SetStdHandle(stream.standardID, windows.Handle(file.Fd())); err != nil {
		return
	}
}

func detachOwnConsole(stdout, stderr *io.Writer) {
	if stdout == nil || stderr == nil || *stdout != os.Stdout || *stderr != os.Stderr || !ownsDedicatedConsole() {
		return
	}
	streams := []detachableStdFile{
		{standardID: windows.STD_INPUT_HANDLE, osFile: &os.Stdin},
		{standardID: windows.STD_OUTPUT_HANDLE, osFile: &os.Stdout, writer: stdout},
		{standardID: windows.STD_ERROR_HANDLE, osFile: &os.Stderr, writer: stderr},
	}
	detached := make([]detachableStdFile, 0, len(streams))
	for i := range streams {
		if isConsoleStandardHandle(streams[i].standardID, *streams[i].osFile) {
			detached = append(detached, streams[i])
		}
	}
	files := make([]*os.File, len(detached))
	for i := range detached {
		file, err := openDetachedStdFile(detached[i].standardID)
		if err != nil {
			closeDetachedCandidates(files[:i])
			return
		}
		files[i] = file
	}
	freed, _, _ := procFreeConsole.Call() //nolint:errcheck // FreeConsole's BOOL return value defines whether handle replacement is safe.
	if freed == 0 {
		closeDetachedCandidates(files)
		return
	}
	for i := range detached {
		replaceDetachedStdFile(detached[i], files[i])
	}
}
