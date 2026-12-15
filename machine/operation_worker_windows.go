package machine

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// GAM-17: detached durable Operation worker on Windows.
//
// Lock layout. Windows refuses to rename a directory while a file inside it
// is open, so the worker lock cannot be held inside the staged reservation
// directory as on Unix. It is the sibling file ROOT\NAME.lock instead, where
// NAME is the operation directory name (see operationDirName); a lock file
// name cannot collide with an operation directory or with the dot-prefixed
// submit lock and stage directories. Submit takes the
// lock before it publishes the staged directory, exactly as on Unix, so no
// published reservation is ever observable without a held lock: Query cannot
// report a fresh reservation as unknown. request.json and receipt.json are
// still written, synced and published by one directory rename before any
// worker starts, so pre-dispatch persistence and the generation binding are
// unchanged. Submissions of one ID are serialized by the submit lock and only
// the Submit that publishes ROOT\ID locks ROOT\ID.lock for a reservation; a
// leftover lock file from an earlier failed attempt is harmless because its
// lock is not held.
//
// Lock handoff. A LockFileEx lock belongs to the process that took it, not to
// the handle: an inherited handle does not carry the lock and the lock ends
// when the locking process exits. The handoff therefore uses two lock bytes:
// Submit holds byte 0 (submitLockByte); the worker, on the inherited handle,
// validates the current reservation token before and after taking byte 1
// (workerLockByte), then confirms that byte 0 is still held. Submit waits for
// a token-matched receipt transition, worker exit or the handoff timeout before
// releasing byte 0. A held byte alone is not a handoff acknowledgement: a late
// worker can share the stable lock file with a newer reservation. Query locks
// the whole file, so it sees the reservation as live while either byte is
// held, and as lost only after both are released.

const (
	submitLockByte = 0
	workerLockByte = 1

	// OperationWorkerLockEnv carries the inherited lock handle value from
	// Submit to `gam operation-worker`.
	OperationWorkerLockEnv = "GAM_OPERATION_WORKER_LOCK"
)

// workerHandoffTimeout bounds how long Submit waits for the token-matched
// worker to acknowledge the handoff. A worker that starts later refuses to
// run, so the operation is reported unknown and is never replayed.
const workerHandoffTimeout = 30 * time.Second

// operationWorkerSupported reports whether Submit can start a worker here.
func operationWorkerSupported() error { return nil }

// operationDirName is the directory name of an operation in the store.
// Windows file names are case-insensitive but operation IDs are not, so an
// ID with uppercase letters is stored under its lowercase form followed by a
// dot and a hex mask of the uppercase positions (bit i%4 of digit i/4, with
// trailing zero digits trimmed): "Job1" is "job1.1". An ID without uppercase
// letters is its own name, and no ID contains a dot, so distinct IDs never
// share a name, even ignoring case. The hex digits never spell "lock", so
// no name is also a worker lock file name. At most 161 characters long, a
// name fits in one NTFS path component.
func operationDirName(id string) string {
	name := []byte(id)
	mask := make([]byte, (len(id)+3)/4)
	upper := false
	for i, c := range name {
		if 'A' <= c && c <= 'Z' {
			name[i] = c + 'a' - 'A'
			mask[i/4] |= 1 << (i % 4)
			upper = true
		}
	}
	if !upper {
		return id
	}
	for i, m := range mask {
		mask[i] = "0123456789abcdef"[m]
	}
	return string(name) + "." + strings.TrimRight(string(mask), "0")
}

func workerLockFile(root, id string) string {
	return filepath.Join(root, operationDirName(id)+".lock")
}

// stagedWorkerLockFile is the lock Submit takes before publication; on
// Windows it is already at its final path, outside the staged directory.
func stagedWorkerLockFile(root, _, id string) string { return workerLockFile(root, id) }

// lockReservation takes Submit's lock byte without waiting and confirms that
// no worker holds its byte. Either byte is held only by a live reservation;
// Submit reaches here only when the operation directory does not exist, so a
// held byte means a worker of a removed operation directory is still
// running. Sharing its lock would let it keep the new reservation looking
// live, write its receipt into the new directory and make the new worker
// refuse to run, so the ID is refused until that worker ends.
func lockReservation(file string) (*os.File, error) {
	h, err := openLockFile(file)
	if err != nil {
		return nil, err
	}
	err = lockByte(h, submitLockByte, true)
	if err == nil {
		if err = lockByte(h, workerLockByte, true); err == nil {
			err = unlockByte(h, workerLockByte)
		}
		if err != nil {
			err = errors.Join(err, unlockByte(h, submitLockByte))
		}
	}
	if err != nil {
		err = errors.Join(err, windows.CloseHandle(h))
		if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
			err = errors.Join(errLockHeld, err)
		}
		return nil, &os.PathError{Op: "lock", Path: file, Err: err}
	}
	return os.NewFile(uintptr(h), file), nil
}

func lockByte(h windows.Handle, offset uint32, immediate bool) error {
	flags := uint32(windows.LOCKFILE_EXCLUSIVE_LOCK)
	if immediate {
		flags |= windows.LOCKFILE_FAIL_IMMEDIATELY
	}
	return windows.LockFileEx(h, flags, 0, 1, 0, &windows.Overlapped{Offset: offset})
}

func unlockByte(h windows.Handle, offset uint32) error {
	return windows.UnlockFileEx(h, 0, 1, 0, &windows.Overlapped{Offset: offset})
}

// operationWorkerReady reports whether this reservation's worker has
// validated its token and advanced the durable receipt. A held lock byte by
// itself is not an acknowledgement: a delayed worker for a removed
// reservation can still hold that byte while a new reservation is starting.
// This acknowledgement is needed only for Windows' two-byte lock handoff.
func operationWorkerReady(dir, id, workerToken string) bool {
	rec, err := readWorkerRecord(dir, workerToken)
	if err != nil {
		return false
	}
	var r OperationReceipt
	if err = readJSON(filepath.Join(dir, "receipt.json"), &r); err != nil {
		return false
	}
	if r.ID != id || r.MachineID != rec.MachineID || r.Generation != rec.Generation ||
		(r.State != OperationRunning && !r.Terminal()) {
		return false
	}
	current, err := readWorkerRecord(dir, workerToken)
	return err == nil && sameOperationRecord(rec, current)
}

// startOperationWorker starts cmd ("gam operation-worker --state-dir DIR
// --id ID") detached from the caller: no console (DETACHED_PROCESS), its own
// process group, and outside the caller's job where the job permits it, so
// it survives the submitting CLI or service exiting. Only the standard
// handles (NUL) and an inheritable duplicate of the lock handle are
// inherited (PROC_THREAD_ATTRIBUTE_HANDLE_LIST, built by os/exec from
// AdditionalInheritedHandles); the handle value is passed in
// OperationWorkerLockEnv. Errors after start carry errOperationWorkerStarted:
// the receipt may no longer be rewritten as failed, and a worker that cannot
// adopt the lock leaves an unknown outcome.
func startOperationWorker(cmd *exec.Cmd, lock *os.File, dir, id, workerToken string) error {
	return startOperationWorkerWithTimeout(cmd, lock, dir, id, workerToken, workerHandoffTimeout)
}

func startOperationWorkerWithTimeout(cmd *exec.Cmd, lock *os.File, dir, id, workerToken string, timeout time.Duration) (err error) {
	self := windows.CurrentProcess()
	var inherited windows.Handle
	if err := windows.DuplicateHandle(self, windows.Handle(lock.Fd()), self, &inherited, 0, true, windows.DUPLICATE_SAME_ACCESS); err != nil {
		return fmt.Errorf("start operation worker: duplicate lock handle: %w", err)
	}
	started := false
	defer func() {
		err = errors.Join(err, windows.CloseHandle(inherited))
		if started && err != nil {
			err = errors.Join(errOperationWorkerStarted, err)
		}
	}()
	cmd.Env = append(cmd.Environ(), OperationWorkerLockEnv+"="+strconv.FormatUint(uint64(inherited), 10))
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags:              windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP | jobBreakawayFlag(),
		AdditionalInheritedHandles: []syscall.Handle{syscall.Handle(inherited)},
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	started = true
	err = awaitWorkerLock(uint32(cmd.Process.Pid), func() bool {
		return operationWorkerReady(dir, id, workerToken)
	}, timeout)
	// Release Submit's byte explicitly: the worker shares this file object,
	// so closing the handle alone is not guaranteed to release it while
	// Submit's process lives.
	return errors.Join(err, unlockByte(windows.Handle(lock.Fd()), submitLockByte))
}

// awaitWorkerLock waits until the spawned worker has acknowledged its
// token-matched reservation, exits or the handoff times out. Checking the
// receipt (rather than the shared lock byte) prevents a delayed worker for a
// removed reservation from acknowledging a newer Submit.
func awaitWorkerLock(pid uint32, ready func() bool, timeout time.Duration) (err error) {
	// exec.Cmd holds its own process handle until Wait, so pid is not reused.
	process, err := windows.OpenProcess(windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, windows.CloseHandle(process)) }()
	deadline := time.Now().Add(timeout)
	for {
		if ready() {
			return nil
		}
		event, waitErr := windows.WaitForSingleObject(process, 0)
		if waitErr != nil || event == windows.WAIT_OBJECT_0 {
			return waitErr
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return nil
		}
		wait := 10 * time.Millisecond
		if remaining < wait {
			wait = remaining
		}
		ms := uint32(wait / time.Millisecond)
		if ms == 0 {
			ms = 1
		}
		if _, err = windows.WaitForSingleObject(process, ms); err != nil {
			return err
		}
	}
}

// jobBreakawayFlag returns CREATE_BREAKAWAY_FROM_JOB when the caller runs in a
// job (for example a terminal's or a service host's) that permits breakaway;
// without that permission CreateProcess with the flag may fail. A job with
// silent breakaway already excludes the worker, and with neither flag the
// worker stays in the job and can be terminated when the job closes. Only the
// caller's immediate job is inspected; nested-job behavior depends on the
// effective limits applied by Windows. In the tested nested case (outer job
// denies, inner permits), CreateProcess succeeds but closing both jobs leaves
// an unknown operation; the breakaway flag does not imply escape from every
// outer job.
func jobBreakawayFlag() uint32 {
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	if err := windows.QueryInformationJobObject(0, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil); err != nil {
		return 0 // not in a job
	}
	limits := info.BasicLimitInformation.LimitFlags
	if limits&windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK != 0 && limits&windows.JOB_OBJECT_LIMIT_SILENT_BREAKAWAY_OK == 0 {
		return windows.CREATE_BREAKAWAY_FROM_JOB
	}
	return 0
}

// adoptWorkerLock, in the worker, makes the inherited handle non-inheritable
// so the workload cannot hold the lock, takes the worker's lock byte and then
// confirms that Submit still holds its byte. If Submit's byte is free, the
// reservation may already have been observed as unknown, so the worker must
// not run.
func adoptWorkerLock(lock *os.File) error {
	h := windows.Handle(lock.Fd())
	if err := windows.SetHandleInformation(h, windows.HANDLE_FLAG_INHERIT, 0); err != nil {
		return fmt.Errorf("adopt operation worker lock: %w", err)
	}
	if err := lockByte(h, workerLockByte, false); err != nil {
		return fmt.Errorf("adopt operation worker lock: %w", err)
	}
	err := lockByte(h, submitLockByte, true)
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return nil
	}
	if err == nil {
		err = errors.Join(errors.New("reservation lock was released before the worker adopted it"), unlockByte(h, submitLockByte))
	}
	return fmt.Errorf("adopt operation worker lock: %w", errors.Join(err, unlockByte(h, workerLockByte)))
}

// InheritedWorkerLock returns, in `gam operation-worker`, the lock handle
// that startOperationWorker passed in OperationWorkerLockEnv. The variable
// is removed so that the workload does not see it.
func InheritedWorkerLock() (*os.File, error) {
	value, ok := os.LookupEnv(OperationWorkerLockEnv)
	if !ok {
		return nil, errors.New("operation worker lock handle not provided")
	}
	if err := os.Unsetenv(OperationWorkerLockEnv); err != nil {
		return nil, err
	}
	n, err := strconv.ParseUint(value, 10, 64)
	if err != nil || n == 0 || windows.Handle(n) == windows.InvalidHandle {
		return nil, errors.New("invalid operation worker lock handle")
	}
	h := windows.Handle(n)
	if kind, err := windows.GetFileType(h); err != nil || kind != windows.FILE_TYPE_DISK {
		return nil, errors.New("invalid operation worker lock handle")
	}
	return os.NewFile(uintptr(h), "operation-lock"), nil
}

// replaceFile atomically replaces newname with oldname, both in the same
// directory. os.Rename (MoveFileEx) fails with access denied while another
// process has newname open, for example a concurrent Query reading the
// receipt. os.Root.Rename uses POSIX rename semantics, which replace a file
// that readers opened with FILE_SHARE_DELETE (see readFileShared).
func replaceFile(oldname, newname string) error {
	root, err := os.OpenRoot(filepath.Dir(newname))
	if err != nil {
		return err
	}
	return errors.Join(root.Rename(filepath.Base(oldname), filepath.Base(newname)), root.Close())
}

// readFileShared is os.ReadFile, but opens the file with FILE_SHARE_DELETE
// so that a concurrent replaceFile is not refused.
func readFileShared(file string) (data []byte, err error) {
	p, err := windows.UTF16PtrFromString(file)
	if err != nil {
		return nil, err
	}
	var h windows.Handle
	// Windows can briefly deny opening a name being atomically replaced,
	// including when the old target becomes delete-pending during lookup.
	// Bound retries to opening metadata; permanent failures still propagate.
	deadline := time.Now().Add(100 * time.Millisecond)
	for {
		h, err = windows.CreateFile(p, windows.GENERIC_READ,
			windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
			nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
		if err == nil {
			break
		}
		if (!errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_SHARING_VIOLATION)) || time.Now().After(deadline) {
			return nil, &os.PathError{Op: "open", Path: file, Err: err}
		}
		time.Sleep(time.Millisecond)
	}
	f := os.NewFile(uintptr(h), file)
	defer func() { err = errors.Join(err, f.Close()) }()
	// Most receipts fit in the first buffer. Avoid an extra metadata query
	// for them, but keep reading until EOF even after a short read.
	data = make([]byte, 0, bytes.MinRead)
	for len(data) < cap(data) {
		n, readErr := f.Read(data[len(data):cap(data)])
		data = data[:len(data)+n]
		if readErr == io.EOF {
			return data, nil
		}
		if readErr != nil {
			return data, readErr
		}
	}
	// Query the open handle, since the name may already refer to a newer
	// record. Failure to get a size hint must not prevent a successful read.
	var info windows.ByHandleFileInformation
	var size uint32
	if err := windows.GetFileInformationByHandle(h, &info); err == nil && info.FileSizeHigh == 0 {
		size = info.FileSizeLow
	}
	return readSharedRemainder(f, data, size)
}

func readSharedRemainder(r io.Reader, prefix []byte, size uint32) ([]byte, error) {
	// Twice the input limit accommodates base64 stdin and metadata. Bound
	// only the allocation hint: the record can grow or shrink before EOF.
	buf := bytes.NewBuffer(prefix)
	if size > uint32(len(prefix)) && size <= 2*MaxOperationInput {
		buf.Grow(int(size) - len(prefix) + bytes.MinRead) // room for the EOF probe
	}
	_, err := buf.ReadFrom(r)
	return buf.Bytes(), err
}
