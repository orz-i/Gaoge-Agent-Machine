package machine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	wslcBackendName = "wslc"
	minWSLCMinMajor = 2
	minWSLCMinMinor = 9
	minWSLCMinPatch = 3
	minVHDBytes     = 16 << 20 // 16 MiB minimum VHD size for usable ext4 formatting
)

// ErrWSLCPidsUnsupported reports that WSLC cannot provide the PID isolation
// required by the container contract. RLIMIT_NPROC does not constrain UID 0.
var ErrWSLCPidsUnsupported = errors.New("WSLC cannot enforce a PID limit for root workloads; use Docker or explicitly accept unbounded processes with AllowUnboundedPids (--wslc-allow-unbounded-pids)")

// WSLCOptions configures a Windows WSL Containers (wslc.exe) backend.
// WSLC runs each user's OCI Linux containers inside an isolated Hyper-V
// session utility VM without requiring Docker Desktop.
//
// Security notes observed on WSL 3.0.5 / Linux 6.18:
//   - CPU quota, hard RAM limit, --cap-drop ALL, Seccomp filter, bounded
//     /tmp and /dev/shm tmpfs, and --network none are enforced natively.
//   - WSL2 kernels do not enforce cgroup memory.swap.max; swap limits are not
//     enforced.
//   - WSLC has no --pids-limit flag and root bypasses RLIMIT_NPROC. Workload
//     execution fails closed unless AllowUnboundedPids explicitly accepts this
//     limitation; an explicit ContainerConfig.PidsLimit is always rejected.
//   - WSLC CLI has no --security-opt no-new-privileges flag; containers are
//     created with GAM_GUEST_NO_NEW_PRIVS=1 so GAM guest-managed paths
//     (SubmitOperation, StartTerminal, StartDesktop, and all HTTP/WS server
//     endpoints) apply PR_SET_NO_NEW_PRIVS (NoNewPrivs=1) before spawning
//     workload processes. Direct WSLC.Run (gam container run --runtime wslc)
//     bypasses the GAM guest helper and therefore runs with NoNewPrivs=0.
type WSLCOptions struct {
	// Executable overrides the path to wslc.exe (defaults to PATH / C:\Program Files\WSL\wslc.exe).
	Executable string
	// Session optionally pins all CLI calls to a specific WSLC session (--session).
	Session string
	// WorkspaceVHDBytes, when positive, creates persistent Workspaces using
	// WSLC's `vhd` volume driver with an OS-enforced hard disk quota in bytes
	// (minimum 16 MiB). When zero, the default `guest` volume driver is used.
	WorkspaceVHDBytes int64
	// AllowUnboundedPids explicitly accepts that root workloads have no enforced
	// process/thread limit. False rejects creation, start, and guest execution;
	// inspection, stop, removal, and workspace management remain available.
	AllowUnboundedPids bool
}

type wslcExecOutput struct {
	stdout   []byte
	stderr   []byte
	exitCode int
}

// wslcRunner abstracts wslc.exe process invocation for cross-platform unit tests.
type wslcRunner interface {
	Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error)
	StartInteractive(ctx context.Context, args []string) (containerTerminalTransport, error)
}

type osWSLCRunner struct {
	executable string
}

func (r *osWSLCRunner) Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	cmd := exec.CommandContext(ctx, r.executable, args...)
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	if err == nil {
		return 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), nil
	}
	return -1, err
}

type wslcProcessTransport struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *io.PipeReader
	exited chan struct{}

	closeOnce sync.Once
	closeErr  error
	waitErr   error
}

func (t *wslcProcessTransport) WriteFrame(data []byte, deadline time.Duration) error {
	done := make(chan error, 1)
	go func() {
		_, err := t.stdin.Write(data)
		done <- err
	}()
	timer := time.NewTimer(deadline)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		return errors.Join(context.DeadlineExceeded, t.Close())
	}
}

func (t *wslcProcessTransport) ReadFrames(dst *io.PipeWriter) {
	_, err := io.Copy(dst, t.stdout)
	dst.CloseWithError(err)
}

func (t *wslcProcessTransport) Close() error {
	t.closeOnce.Do(func() {
		stdinErr := t.stdin.Close()
		if errors.Is(stdinErr, os.ErrClosed) {
			stdinErr = nil
		}
		// Closing the pipe reader unblocks both ReadFrames and os/exec's
		// internal stdout copier immediately without violating StdoutPipe rules.
		stdoutErr := t.stdout.Close()
		var killErr error
		select {
		case <-t.exited:
			// Process already exited cleanly; avoid Windows TerminateProcess(ERROR_ACCESS_DENIED).
		default:
			if t.cmd.Process != nil {
				killErr = t.cmd.Process.Kill()
				if errors.Is(killErr, os.ErrProcessDone) {
					killErr = nil
				}
			}
			<-t.exited
		}
		waitErr := t.waitErr
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			waitErr = nil
		}
		// If the process finished cleanly while Kill raced with exit, discard the benign Kill error.
		if killErr != nil && waitErr == nil {
			killErr = nil
		}
		t.closeErr = errors.Join(stdinErr, stdoutErr, killErr, waitErr)
	})
	return t.closeErr
}

func (r *osWSLCRunner) StartInteractive(ctx context.Context, args []string) (containerTerminalTransport, error) {
	cmd := exec.CommandContext(ctx, r.executable, args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdoutR, stdoutW := io.Pipe()
	cmd.Stdout = stdoutW
	cmd.Stderr = io.Discard
	if err := cmd.Start(); err != nil {
		return nil, errors.Join(err, stdin.Close(), stdoutR.Close(), stdoutW.Close())
	}
	t := &wslcProcessTransport{
		cmd:    cmd,
		stdin:  stdin,
		stdout: stdoutR,
		exited: make(chan struct{}),
	}
	go func() {
		defer close(t.exited)
		t.waitErr = cmd.Wait()
		if closeErr := stdoutW.Close(); closeErr != nil && t.waitErr == nil {
			t.waitErr = closeErr
		}
	}()
	return t, nil
}

// WSLC is a Windows ContainerBackend powered by Microsoft's built-in WSL
// Containers CLI (wslc.exe) for the control plane and the GAM guest CLI over
// `wslc exec -i` for files, durable operations, PTY terminals, and desktops.
type WSLC struct {
	runner             wslcRunner
	session            string
	scope              string
	workspaceVHDBytes  int64
	allowUnboundedPids bool
}

var _ ContainerBackend = (*WSLC)(nil)

func validateWSLCArg(kind, value string) error {
	if value == "" || strings.HasPrefix(value, "-") {
		return fmt.Errorf("invalid WSLC %s: must be non-empty and must not start with '-'", kind)
	}
	for _, r := range value {
		if r <= 0x1f || r == 0x7f || r == ' ' || r == '\t' {
			return fmt.Errorf("invalid WSLC %s: contains whitespace or control characters", kind)
		}
	}
	return nil
}

func newWSLC(runner wslcRunner, opts WSLCOptions, scope string) (*WSLC, error) {
	if opts.WorkspaceVHDBytes < 0 {
		return nil, errors.New("WorkspaceVHDBytes must be nonnegative")
	}
	if opts.WorkspaceVHDBytes > 0 && opts.WorkspaceVHDBytes < minVHDBytes {
		return nil, fmt.Errorf("WorkspaceVHDBytes must be at least %d bytes (16 MiB)", minVHDBytes)
	}
	session := strings.TrimSpace(opts.Session)
	if session != "" {
		if err := validateWSLCArg("session", session); err != nil {
			return nil, err
		}
	}
	if scope != "" {
		if err := validateContainerScope(scope); err != nil {
			return nil, err
		}
	}
	return &WSLC{
		runner:             runner,
		session:            session,
		scope:              scope,
		workspaceVHDBytes:  opts.WorkspaceVHDBytes,
		allowUnboundedPids: opts.AllowUnboundedPids,
	}, nil
}

// Close releases client state only; it does not stop containers or the WSLC session.
func (w *WSLC) Close() error { return nil }

func (w *WSLC) requireExecutionConsent() error {
	if !w.allowUnboundedPids {
		return ErrWSLCPidsUnsupported
	}
	return nil
}

func (w *WSLC) baseArgs(args ...string) []string {
	if w.session == "" {
		return args
	}
	out := make([]string, 0, len(args)+2)
	out = append(out, "--session", w.session)
	out = append(out, args...)
	return out
}

func (w *WSLC) runCLI(ctx context.Context, args ...string) (wslcExecOutput, error) {
	var stdout, stderr bytes.Buffer
	code, err := w.runner.Run(ctx, w.baseArgs(args...), nil, &stdout, &stderr)
	out := wslcExecOutput{stdout: stdout.Bytes(), stderr: stderr.Bytes(), exitCode: code}
	if err != nil {
		return out, err
	}
	if code != 0 {
		return out, classifyWSLCError(args, code, stderr.String(), stdout.String())
	}
	return out, nil
}

func classifyWSLCError(args []string, code int, stderrText, stdoutText string) error {
	msg := strings.TrimSpace(stderrText)
	if msg == "" {
		msg = strings.TrimSpace(stdoutText)
	}
	lower := strings.ToLower(msg)
	if strings.Contains(lower, "no such") ||
		strings.Contains(lower, "not found") ||
		strings.Contains(msg, "找不到") {
		return fmt.Errorf("wslc %s: %s: %w", strings.Join(args, " "), msg, os.ErrNotExist)
	}
	return fmt.Errorf("wslc %s exited %d: %s", strings.Join(args, " "), code, msg)
}

func parseWSLCVersion(raw string) (major, minor, patch int, err error) {
	fields := strings.Fields(strings.TrimSpace(raw))
	for _, f := range fields {
		parts := strings.Split(strings.TrimPrefix(f, "v"), ".")
		if len(parts) < 3 {
			continue
		}
		maj, e1 := strconv.Atoi(parts[0])
		minV, e2 := strconv.Atoi(parts[1])
		pat, e3 := strconv.Atoi(parts[2])
		if e1 == nil && e2 == nil && e3 == nil {
			return maj, minV, pat, nil
		}
	}
	return 0, 0, 0, fmt.Errorf("unrecognized wslc version output: %q", strings.TrimSpace(raw))
}

func wslcVersionAtLeast(major, minor, patch int) bool {
	if major != minWSLCMinMajor {
		return major > minWSLCMinMajor
	}
	if minor != minWSLCMinMinor {
		return minor > minWSLCMinMinor
	}
	return patch >= minWSLCMinPatch
}

func (w *WSLC) checkVersion(ctx context.Context) error {
	out, err := w.runCLI(ctx, "--version")
	if err != nil {
		return fmt.Errorf("probe wslc version: %w", err)
	}
	maj, minV, pat, err := parseWSLCVersion(string(out.stdout))
	if err != nil {
		return err
	}
	if !wslcVersionAtLeast(maj, minV, pat) {
		return fmt.Errorf("wslc %d.%d.%d is unsupported; require WSLC >= %d.%d.%d", maj, minV, pat, minWSLCMinMajor, minWSLCMinMinor, minWSLCMinPatch)
	}
	return nil
}
