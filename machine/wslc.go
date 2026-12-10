package machine

import (
	"bytes"
	"context"
	"encoding/json"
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

// --- JSON DTOs matching empirically verified wslc 3.0.5 inspect output ---

type wslcVolumeInspect struct {
	Name       string            `json:"Name"`
	Driver     string            `json:"Driver"`
	Labels     map[string]string `json:"Labels"`
	Mountpoint string            `json:"Mountpoint"`
	Options    map[string]string `json:"Options"`
}

type wslcImageInspect struct {
	ID     string `json:"Id"`
	Os     string `json:"Os"`
	Config *struct {
		Labels  map[string]string   `json:"Labels"`
		Volumes map[string]struct{} `json:"Volumes"`
	} `json:"Config"`
}

type wslcMount struct {
	Type        string `json:"Type"`
	Name        string `json:"Name"`
	Source      string `json:"Source"`
	Destination string `json:"Destination"`
	ReadWrite   bool   `json:"ReadWrite"`
}

type wslcContainerInspect struct {
	ID      string            `json:"Id"`
	Name    string            `json:"Name"`
	Image   string            `json:"Image"`
	Created string            `json:"Created"`
	Labels  map[string]string `json:"Labels"`
	Config  *struct {
		Image  string            `json:"Image"`
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
	Mounts []wslcMount `json:"Mounts"`
	State  *struct {
		Status     string `json:"Status"`
		Running    bool   `json:"Running"`
		ExitCode   int    `json:"ExitCode"`
		StartedAt  string `json:"StartedAt"`
		FinishedAt string `json:"FinishedAt"`
	} `json:"State"`
}

// wslcContainerListItem decodes only the container ID from `wslc list --format json`.
// Real wslc 3.0.5 emits NDJSON where `Labels` is a comma-separated string (whose
// values may themselves contain embedded JSON commas), so ownership is always
// verified via full `wslc inspect -f json`.
type wslcContainerListItem struct {
	ID string `json:"ID"`
}

func (c wslcContainerInspect) allLabels() map[string]string {
	if c.Config != nil && len(c.Config.Labels) > 0 {
		return c.Config.Labels
	}
	return c.Labels
}

func decodeSingleJSON[T any](raw []byte, kind string) (T, error) {
	var zero T
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return zero, fmt.Errorf("empty wslc %s inspect output: %w", kind, os.ErrNotExist)
	}
	if trimmed[0] == '[' {
		var items []T
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return zero, fmt.Errorf("decode wslc %s inspect: %w", kind, err)
		}
		if len(items) == 0 {
			return zero, fmt.Errorf("wslc %s not found: %w", kind, os.ErrNotExist)
		}
		return items[0], nil
	}
	var single T
	if err := json.Unmarshal(trimmed, &single); err != nil {
		return zero, fmt.Errorf("decode wslc %s inspect: %w", kind, err)
	}
	return single, nil
}

func formatCPUsFlag(nanoCPUs int64) string {
	whole := nanoCPUs / defaultNanoCPUs
	frac := nanoCPUs % defaultNanoCPUs
	if frac == 0 {
		return strconv.FormatInt(whole, 10)
	}
	fracStr := strings.TrimRight(fmt.Sprintf("%09d", frac), "0")
	return fmt.Sprintf("%d.%s", whole, fracStr)
}

func formatBytesFlag(n int64) string {
	switch {
	case n%(1<<20) == 0:
		return fmt.Sprintf("%dM", n>>20)
	case n%(1<<10) == 0:
		return fmt.Sprintf("%dK", n>>10)
	default:
		return strconv.FormatInt(n, 10)
	}
}

func labelArgs(labels map[string]string) []string {
	args := make([]string, 0, len(labels)*2)
	// Emit in deterministic order (owner first, then scope) for clean testing.
	if v, ok := labels[dockerOwnerLabel]; ok {
		args = append(args, "-l", dockerOwnerLabel+"="+v)
	}
	if v, ok := labels[dockerScopeLabel]; ok {
		args = append(args, "-l", dockerScopeLabel+"="+v)
	}
	return args
}

// --- Workspace Management ---

// CreateWorkspace allocates an independent WSLC named volume (`guest` by
// default, or a hard-quota `vhd` volume when WorkspaceVHDBytes > 0).
func (w *WSLC) CreateWorkspace(ctx context.Context) (string, error) {
	name := resourceName("gam-workspace-")
	args := []string{"volume", "create"}
	if w.workspaceVHDBytes > 0 {
		args = append(args, "-d", "vhd", "-o", "SizeBytes="+strconv.FormatInt(w.workspaceVHDBytes, 10))
	} else {
		args = append(args, "-d", "guest")
	}
	args = append(args, labelArgs(containerResourceLabels(w.scope, dockerWorkspaceLabel))...)
	args = append(args, name)
	if _, err := w.runCLI(ctx, args...); err != nil {
		return name, fmt.Errorf("create workspace %s: %w", name, err)
	}
	return name, nil
}

func (w *WSLC) workspace(ctx context.Context, name string) error {
	if !strings.HasPrefix(name, "gam-workspace-") {
		return ErrUnmanagedResource
	}
	out, err := w.runCLI(ctx, "volume", "inspect", "-f", "json", name)
	if err != nil {
		return err
	}
	v, err := decodeSingleJSON[wslcVolumeInspect](out.stdout, "volume")
	if err != nil {
		return err
	}
	if v.Name != name || !ownsContainerResource(v.Labels, w.scope, dockerWorkspaceLabel) {
		return ErrUnmanagedResource
	}
	switch v.Driver {
	case "guest", "local":
		if len(v.Options) > 0 {
			return ErrUnmanagedResource
		}
	case "vhd":
		for k := range v.Options {
			if k != "SizeBytes" {
				return ErrUnmanagedResource
			}
		}
	default:
		return ErrUnmanagedResource
	}
	return nil
}

func (w *WSLC) RemoveWorkspace(ctx context.Context, name string) error {
	if err := w.workspace(ctx, name); err != nil {
		return err
	}
	_, err := w.runCLI(ctx, "volume", "remove", name)
	return err
}

func (w *WSLC) ListWorkspaces(ctx context.Context) ([]string, error) {
	if w.scope == "" {
		return nil, errors.New("WSLC resource listing requires a scope")
	}
	out, err := w.runCLI(ctx, "volume", "list", "-q")
	if err != nil {
		// Fallback to table output if -q is unsupported in a future CLI change.
		out, err = w.runCLI(ctx, "volume", "list")
		if err != nil {
			return nil, err
		}
	}
	items := make([]string, 0)
	for _, line := range strings.Split(string(out.stdout), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) == 0 {
			continue
		}
		name := fields[len(fields)-1]
		if !strings.HasPrefix(name, "gam-workspace-") {
			continue
		}
		if err := w.workspace(ctx, name); err != nil {
			if errors.Is(err, ErrUnmanagedResource) || errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, err
		}
		items = append(items, name)
	}
	return items, nil
}

// --- Machine Lifecycle ---

func (w *WSLC) inspectImage(ctx context.Context, ref string) (wslcImageInspect, error) {
	if err := validateWSLCArg("image", ref); err != nil {
		return wslcImageInspect{}, fmt.Errorf("inspect image: %w", err)
	}
	out, err := w.runCLI(ctx, "image", "inspect", "-f", "json", ref)
	if err != nil {
		return wslcImageInspect{}, fmt.Errorf("inspect image: %w", err)
	}
	return decodeSingleJSON[wslcImageInspect](out.stdout, "image")
}

// Create creates a stopped WSLC Linux container machine using a preloaded
// image providing /bin/sh and sleep. Host bind mounts and image-declared
// volumes are rejected; default network is disabled (--network none).
func (w *WSLC) Create(ctx context.Context, cfg ContainerConfig) (ContainerInfo, error) {
	if err := w.requireExecutionConsent(); err != nil {
		return ContainerInfo{}, err
	}
	if cfg.PidsLimit != 0 {
		return ContainerInfo{}, fmt.Errorf("%w: explicit PidsLimit=%d is unsupported even in compatibility mode", ErrWSLCPidsUnsupported, cfg.PidsLimit)
	}
	cfg, err := normalizeContainerConfig(cfg)
	if err != nil {
		return ContainerInfo{}, err
	}
	if err := w.workspace(ctx, cfg.Workspace); err != nil {
		return ContainerInfo{}, fmt.Errorf("workspace: %w", err)
	}
	image, err := w.inspectImage(ctx, cfg.Image)
	if err != nil {
		return ContainerInfo{}, err
	}
	if image.ID == "" || image.Config == nil || image.Os != "linux" {
		return ContainerInfo{}, errors.New("image must have a Linux image ID and configuration")
	}
	if len(image.Config.Volumes) != 0 {
		return ContainerInfo{}, errors.New("image-declared volumes are unsupported; use only the GAM workspace")
	}

	name := resourceName("gam-machine-")
	args := []string{
		"create",
		"--name", name,
		"--network", cfg.NetworkMode,
		"--cpus", formatCPUsFlag(cfg.NanoCPUs),
		"-m", formatBytesFlag(cfg.Memory),
		"--shm-size", formatBytesFlag(cfg.ShmSize),
		"--tmpfs", fmt.Sprintf("/tmp:rw,nosuid,nodev,noexec,size=%d,mode=1777", cfg.TmpfsSize),
		"--cap-drop", "ALL",
		"-v", cfg.Workspace + ":" + dockerWorkspacePath,
		"-w", dockerWorkspacePath,
		"-u", "0:0",
		"-e", GuestNoNewPrivsEnv + "=1",
		"--stop-signal", "SIGTERM",
		"--no-healthcheck",
		"--entrypoint", "/bin/sh",
	}
	args = append(args, labelArgs(containerResourceLabels(w.scope, dockerMachineLabel))...)
	// Pin inspected content ID so a concurrent tag change cannot introduce unvalidated volumes.
	args = append(args, image.ID, "-c", "exec sleep infinity")

	out, err := w.runCLI(ctx, args...)
	if err != nil {
		return ContainerInfo{}, fmt.Errorf("create machine %s: %w", name, err)
	}
	id := strings.TrimSpace(string(out.stdout))
	if id == "" {
		id = name
	}
	info, err := w.Inspect(ctx, id)
	if err != nil {
		return ContainerInfo{Info: Info{ID: id, Backend: wslcBackendName, Workspace: cfg.Workspace}}, err
	}
	return info, nil
}

func (w *WSLC) inspectOwned(ctx context.Context, id string) (wslcContainerInspect, error) {
	if strings.TrimSpace(id) == "" {
		return wslcContainerInspect{}, errors.New("machine ID required")
	}
	if err := validateWSLCArg("machine ID", id); err != nil {
		return wslcContainerInspect{}, err
	}
	if w.scope != "" && !fullDockerContainerID.MatchString(id) {
		return wslcContainerInspect{}, ErrUnmanagedResource
	}
	out, err := w.runCLI(ctx, "inspect", "-t", "container", "-f", "json", id)
	if err != nil {
		return wslcContainerInspect{}, err
	}
	c, err := decodeSingleJSON[wslcContainerInspect](out.stdout, "container")
	if err != nil {
		return wslcContainerInspect{}, err
	}
	if !ownsContainerResource(c.allLabels(), w.scope, dockerMachineLabel) {
		return wslcContainerInspect{}, ErrUnmanagedResource
	}
	if w.scope != "" && c.ID != id {
		return wslcContainerInspect{}, ErrUnmanagedResource
	}
	if err := w.verifyContainerMounts(ctx, c); err != nil {
		return wslcContainerInspect{}, err
	}
	return c, nil
}

func (w *WSLC) verifyContainerMounts(ctx context.Context, c wslcContainerInspect) error {
	workspaceFound := false
	for _, m := range c.Mounts {
		if m.Destination == dockerWorkspacePath {
			if workspaceFound || m.Type != "volume" {
				return ErrUnmanagedResource
			}
			workspaceFound = true
		}
		switch m.Type {
		case "volume":
			volName := m.Name
			if volName == "" {
				volName = m.Source
			}
			// Always re-verify workspace ownership, labels, and driver allowlist
			// (whether scoped or unscoped) rather than trusting name prefix alone.
			if err := w.workspace(ctx, volName); err != nil {
				return fmt.Errorf("machine volume: %w", err)
			}
		case "tmpfs":
			// Private scratch storage is not an external host resource.
		default:
			return ErrUnmanagedResource
		}
	}
	if !workspaceFound {
		return ErrUnmanagedResource
	}
	return nil
}

func (w *WSLC) Inspect(ctx context.Context, id string) (ContainerInfo, error) {
	c, err := w.inspectOwned(ctx, id)
	if err != nil {
		return ContainerInfo{}, err
	}
	return w.containerInfo(ctx, c), nil
}

func (w *WSLC) resolveCapabilities(ctx context.Context, c wslcContainerInspect) (guest, desktop bool) {
	labels := c.allLabels()
	_, hasGuestLabel := labels[guestCapabilityLabel]
	guest = labels[guestCapabilityLabel] == "1"
	desktop = labels[desktopCapabilityLabel] == "1" && guest
	// Only fall back to inspecting the image when container labels do not carry
	// the guest capability label (avoids redundant wslc image inspect calls).
	if !hasGuestLabel && c.Image != "" {
		if img, err := w.inspectImage(ctx, c.Image); err == nil && img.Config != nil {
			if img.Config.Labels[guestCapabilityLabel] == "1" {
				guest = true
			}
			desktop = img.Config.Labels[desktopCapabilityLabel] == "1" && guest
		}
	}
	return guest, desktop
}

func (w *WSLC) containerInfo(ctx context.Context, c wslcContainerInspect) ContainerInfo {
	var workspace string
	for _, m := range c.Mounts {
		if m.Destination == dockerWorkspacePath {
			if m.Name != "" {
				workspace = m.Name
			} else {
				workspace = m.Source
			}
		}
	}
	state := Stopped
	var rawState string
	if c.State != nil {
		rawState = c.State.Status
		if c.State.Running || c.State.Status == "running" {
			state = Running
		}
	}
	guest, desktop := w.resolveCapabilities(ctx, c)
	imageRef := c.Image
	if c.Config != nil && c.Config.Image != "" {
		imageRef = c.Config.Image
	}
	return ContainerInfo{
		Info: Info{
			ID:        c.ID,
			Backend:   wslcBackendName,
			State:     state,
			Workspace: workspace,
		},
		Image:       imageRef,
		DockerState: rawState,
		Guest:       guest,
		Desktop:     desktop,
	}
}

func (w *WSLC) ListMachines(ctx context.Context) ([]ContainerInfo, error) {
	if w.scope == "" {
		return nil, errors.New("WSLC resource listing requires a scope")
	}
	out, err := w.runCLI(ctx, "list", "--all", "--no-trunc", "--format", "json")
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(out.stdout)
	if len(trimmed) == 0 {
		return []ContainerInfo{}, nil
	}
	var listed []wslcContainerListItem
	if err := json.Unmarshal(trimmed, &listed); err != nil {
		// Fall back to NDJSON lines if a version emits one JSON object per line.
		for _, line := range bytes.Split(trimmed, []byte("\n")) {
			line = bytes.TrimSpace(line)
			if len(line) == 0 {
				continue
			}
			var item wslcContainerListItem
			if lineErr := json.Unmarshal(line, &item); lineErr != nil {
				return nil, fmt.Errorf("decode wslc container list: %w", err)
			}
			listed = append(listed, item)
		}
	}
	items := make([]ContainerInfo, 0, len(listed))
	for _, entry := range listed {
		if entry.ID == "" {
			continue
		}
		info, err := w.Inspect(ctx, entry.ID)
		if errors.Is(err, ErrUnmanagedResource) || errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		items = append(items, info)
	}
	return items, nil
}

func (w *WSLC) Start(ctx context.Context, id string) error {
	if err := w.requireExecutionConsent(); err != nil {
		return err
	}
	c, err := w.inspectOwned(ctx, id)
	if err != nil {
		return err
	}
	_, err = w.runCLI(ctx, "start", c.ID)
	return err
}

func (w *WSLC) Stop(ctx context.Context, id string) error {
	c, err := w.inspectOwned(ctx, id)
	if err != nil {
		return err
	}
	_, err = w.runCLI(ctx, "stop", "-t", "5", c.ID)
	return err
}

func (w *WSLC) Remove(ctx context.Context, id string) error {
	c, err := w.inspectOwned(ctx, id)
	if err != nil {
		return err
	}
	_, err = w.runCLI(ctx, "remove", c.ID)
	return err
}

// --- Execution & Shared GAM Guest Data Plane ---

func (w *WSLC) inspectRunningID(ctx context.Context, id string) (string, error) {
	if err := w.requireExecutionConsent(); err != nil {
		return "", err
	}
	c, err := w.inspectOwned(ctx, id)
	if err != nil {
		return "", err
	}
	if c.State == nil || (!c.State.Running && c.State.Status != "running") {
		return "", errors.New("machine must be running to access operation state")
	}
	return c.ID, nil
}

// Run executes argv inside a running WSLC container via `wslc.exe exec`.
// Optional stdin is bounded before dispatch; stdout and stderr stay strictly
// separated as raw 8-bit binary streams.
func (w *WSLC) Run(ctx context.Context, id string, req Command, streams Streams) (ContainerResult, error) {
	workdir, input, err := prepareContainerExec(req, streams.Stdin)
	if err != nil {
		return ContainerResult{}, err
	}
	if streams.Stdin != nil {
		streams.Stdin = bytes.NewReader(input)
	}
	return w.runContainerCommand(ctx, id, req, workdir, streams)
}

func (w *WSLC) runGuest(ctx context.Context, id string, req Command, streams Streams) (ContainerResult, error) {
	workdir, err := containerWorkdir(req)
	if err != nil {
		return ContainerResult{}, err
	}
	return w.runContainerCommand(ctx, id, req, workdir, streams)
}

func (w *WSLC) runContainerCommand(ctx context.Context, id string, req Command, workdir string, streams Streams) (ContainerResult, error) {
	if strings.HasPrefix(req.Args[0], "-") {
		return ContainerResult{}, errors.New("command executable must not start with '-'")
	}
	if err := ctx.Err(); err != nil {
		return ContainerResult{}, err
	}
	if err := w.requireExecutionConsent(); err != nil {
		return ContainerResult{}, err
	}
	c, err := w.inspectOwned(ctx, id)
	if err != nil {
		return ContainerResult{}, err
	}
	if c.State == nil || (!c.State.Running && c.State.Status != "running") {
		return ContainerResult{}, errors.New("machine is not running")
	}

	args := []string{"exec", "-w", workdir}
	if streams.Stdin != nil {
		args = append(args, "-i")
	}
	args = append(args, c.ID)
	args = append(args, req.Args...)

	stdout, stderr := streams.Stdout, streams.Stderr
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}

	code, err := w.runner.Run(ctx, w.baseArgs(args...), streams.Stdin, stdout, stderr)
	if err != nil {
		return ContainerResult{}, fmt.Errorf("%w: wslc exec: %w", ErrOutcomeUnknown, err)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ContainerResult{}, fmt.Errorf("%w: wslc exec: %w", ErrOutcomeUnknown, ctxErr)
	}
	return ContainerResult{ExitCode: &code}, nil
}

func (w *WSLC) List(ctx context.Context, id, name string) ([]Entry, error) {
	return guestListWith(ctx, w.Run, id, name)
}

func (w *WSLC) MkdirAll(ctx context.Context, id, name string) error {
	return guestFileWith(ctx, w.Run, id, "mkdir", name, nil, nil)
}

func (w *WSLC) RemoveFile(ctx context.Context, id, name string) error {
	return guestFileWith(ctx, w.Run, id, "rm", name, nil, nil)
}

func (w *WSLC) Upload(ctx context.Context, id, name string, src io.Reader) (int64, error) {
	return w.UploadWithLimit(ctx, id, name, src, MaxUploadBytes)
}

// UploadWithLimit streams an upload with the same bound on host and guest.
func (w *WSLC) UploadWithLimit(ctx context.Context, id, name string, src io.Reader, limit int64) (int64, error) {
	return guestUploadWithLimit(ctx, w.runGuest, id, name, src, limit)
}

// UploadWithOptions adds a guest-side content precondition and published digest.
func (w *WSLC) UploadWithOptions(ctx context.Context, id, name string, src io.Reader, opts UploadOptions) (int64, string, error) {
	return guestUploadWithOptions(ctx, w.runGuest, id, name, src, opts)
}

func (w *WSLC) Download(ctx context.Context, id, name string, dst io.Writer) (int64, error) {
	return guestDownloadWith(ctx, w.Run, id, name, dst)
}

func (w *WSLC) SearchFiles(ctx context.Context, id string, req SearchFilesRequest) (SearchFilesResponse, error) {
	return guestSearchFilesWith(ctx, w.runGuest, id, req)
}

func (w *WSLC) PatchFile(ctx context.Context, id string, req PatchFileRequest) (PatchFileResponse, error) {
	return guestPatchFileWith(ctx, w.runGuest, id, req)
}

func (w *WSLC) SubmitOperation(ctx context.Context, machineID, id string, req OperationRequest) (OperationReceipt, error) {
	return guestSubmitOperationWith(ctx, w.inspectRunningID, w.runGuest, machineID, id, req)
}

func (w *WSLC) QueryOperation(ctx context.Context, machineID, id string) (OperationReceipt, error) {
	return guestQueryOperationWith(ctx, w.inspectRunningID, w.Run, machineID, id)
}

func (w *WSLC) CancelOperation(ctx context.Context, machineID, id string) (OperationReceipt, error) {
	return guestCancelOperationWith(ctx, w.inspectRunningID, w.Run, machineID, id)
}

func (w *WSLC) ReadOperationOutput(ctx context.Context, machineID, id, stream string, offset int64, limit int) (OutputChunk, error) {
	return guestReadOperationOutputWith(ctx, w.inspectRunningID, w.Run, machineID, id, stream, offset, limit)
}

func (w *WSLC) hasGuestCapability(ctx context.Context, c wslcContainerInspect) bool {
	if c.allLabels()[guestCapabilityLabel] == "1" {
		return true
	}
	if c.Image != "" {
		if img, err := w.inspectImage(ctx, c.Image); err == nil && img.Config != nil {
			return img.Config.Labels[guestCapabilityLabel] == "1"
		}
	}
	return false
}

func (w *WSLC) StartTerminal(ctx context.Context, id string, req Command, size TerminalSize) (*ContainerTerminal, error) {
	if err := w.requireExecutionConsent(); err != nil {
		return nil, err
	}
	if len(req.Args) == 0 || req.Args[0] == "" || size.Rows == 0 || size.Cols == 0 {
		return nil, errors.New("command and positive terminal size required")
	}
	c, err := w.inspectOwned(ctx, id)
	if err != nil {
		return nil, err
	}
	if c.State == nil || (!c.State.Running && c.State.Status != "running") {
		return nil, errors.New("machine must be running")
	}
	if !w.hasGuestCapability(ctx, c) {
		return nil, errors.New("terminal requires a GAM guest image")
	}
	args := w.baseArgs("exec", "-i", "-w", dockerWorkspacePath, c.ID, guestCLI, "terminal-worker")
	transport, err := w.runner.StartInteractive(ctx, args)
	if err != nil {
		return nil, fmt.Errorf("%w: start wslc guest terminal: %w", ErrOutcomeUnknown, err)
	}
	return startContainerTerminalWithTransport(ctx, transport, req, size)
}

func (w *WSLC) StartDesktop(ctx context.Context, id string, opts DesktopOptions) (*Desktop, error) {
	if err := w.requireExecutionConsent(); err != nil {
		return nil, err
	}
	return startContainerDesktopWith(ctx, id, opts, func(ctx context.Context, id string) error {
		c, err := w.inspectOwned(ctx, id)
		if err != nil {
			return err
		}
		if c.State == nil || (!c.State.Running && c.State.Status != "running") {
			return errors.New("machine must be running")
		}
		if c.Image == "" {
			return errors.New("missing WSLC image configuration")
		}
		img, err := w.inspectImage(ctx, c.Image)
		if err != nil {
			return fmt.Errorf("inspect desktop guest image: %w", err)
		}
		if img.Config == nil || img.Config.Labels[desktopCapabilityLabel] != "1" || img.Config.Labels[guestCapabilityLabel] != "1" {
			return errors.New("desktop requires a GAM desktop guest image")
		}
		return nil
	}, w.StartTerminal)
}
