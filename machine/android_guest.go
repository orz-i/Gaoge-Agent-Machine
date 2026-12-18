package machine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sync"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine/android"
)

type AndroidGuest struct {
	backend *android.Backend
}

var _ CheckedUploadBackend = (*AndroidGuest)(nil)

func NewAndroidGuest(backend *android.Backend) *AndroidGuest {
	return &AndroidGuest{backend: backend}
}

func (g *AndroidGuest) resolve(ctx context.Context, machineID string) (android.DeviceInfo, guestLayout, error) {
	dev, err := g.backend.InspectDevice(ctx, machineID)
	if err != nil {
		return android.DeviceInfo{}, guestLayout{}, err
	}
	if dev.State != v1.Running {
		return android.DeviceInfo{}, guestLayout{}, errors.New("machine must be running")
	}
	remoteCLI, _, err := g.backend.EnsureGuest(ctx, dev.Serial, dev.Arch)
	if err != nil {
		return android.DeviceInfo{}, guestLayout{}, err
	}
	return dev, guestLayout{
		cli: remoteCLI, workspace: android.GuestWorkspacePath,
		stateDir: android.GuestStateDirPath, generation: dev.BootID,
	}, nil
}

func (g *AndroidGuest) runFor(serial string) guestRunFunc {
	return g.runForMode(serial, false)
}

func (g *AndroidGuest) runForMode(serial string, binaryStdout bool) guestRunFunc {
	return func(ctx context.Context, _ string, req Command, streams Streams) (ContainerResult, error) {
		var (
			code int
			err  error
		)
		if binaryStdout {
			code, err = g.backend.ExecGuestBinaryStdout(ctx, serial, req.Args, streams.Stdin, streams.Stdout, streams.Stderr)
		} else {
			code, err = g.backend.ExecGuest(ctx, serial, req.Args, streams.Stdin, streams.Stdout, streams.Stderr)
		}
		var exitErr *exec.ExitError
		if code >= 0 && (err == nil || errors.As(err, &exitErr)) {
			return ContainerResult{ExitCode: &code}, nil
		}
		if err != nil {
			return ContainerResult{}, err
		}
		return ContainerResult{}, ErrOutcomeUnknown
	}
}

func (g *AndroidGuest) inspectRunning(dev android.DeviceInfo) guestInspectRunningFunc {
	return func(context.Context, string) (string, error) { return dev.ID, nil }
}

func (g *AndroidGuest) List(ctx context.Context, id, name string) ([]Entry, error) {
	dev, layout, err := g.resolve(ctx, id)
	if err != nil {
		return nil, err
	}
	return layout.list(ctx, g.runFor(dev.Serial), dev.ID, name)
}

func (g *AndroidGuest) MkdirAll(ctx context.Context, id, name string) error {
	dev, layout, err := g.resolve(ctx, id)
	if err != nil {
		return err
	}
	return layout.file(ctx, g.runFor(dev.Serial), dev.ID, "mkdir", name, nil, nil)
}

func (g *AndroidGuest) RemoveFile(ctx context.Context, id, name string) error {
	dev, layout, err := g.resolve(ctx, id)
	if err != nil {
		return err
	}
	return layout.file(ctx, g.runFor(dev.Serial), dev.ID, "rm", name, nil, nil)
}

func (g *AndroidGuest) Upload(ctx context.Context, id, name string, src io.Reader) (int64, error) {
	return g.UploadWithLimit(ctx, id, name, src, MaxUploadBytes)
}

func (g *AndroidGuest) UploadWithLimit(ctx context.Context, id, name string, src io.Reader, limit int64) (int64, error) {
	dev, layout, err := g.resolve(ctx, id)
	if err != nil {
		return 0, err
	}
	return layout.uploadWithLimit(ctx, g.runFor(dev.Serial), dev.ID, name, src, limit)
}

func (g *AndroidGuest) UploadWithOptions(ctx context.Context, id, name string, src io.Reader, opts UploadOptions) (int64, string, error) {
	dev, layout, err := g.resolve(ctx, id)
	if err != nil {
		return 0, "", err
	}
	return layout.uploadWithOptions(ctx, g.runFor(dev.Serial), dev.ID, name, src, opts)
}

func (g *AndroidGuest) Download(ctx context.Context, id, name string, dst io.Writer) (int64, error) {
	dev, layout, err := g.resolve(ctx, id)
	if err != nil {
		return 0, err
	}
	return layout.download(ctx, g.runForMode(dev.Serial, true), dev.ID, name, dst)
}

func (g *AndroidGuest) SearchFiles(ctx context.Context, id string, req SearchFilesRequest) (SearchFilesResponse, error) {
	dev, layout, err := g.resolve(ctx, id)
	if err != nil {
		return SearchFilesResponse{}, err
	}
	return layout.searchFiles(ctx, g.runFor(dev.Serial), dev.ID, req)
}

func (g *AndroidGuest) PatchFile(ctx context.Context, id string, req PatchFileRequest) (PatchFileResponse, error) {
	dev, layout, err := g.resolve(ctx, id)
	if err != nil {
		return PatchFileResponse{}, err
	}
	return layout.patchFile(ctx, g.runFor(dev.Serial), dev.ID, req)
}

func (g *AndroidGuest) SubmitOperation(ctx context.Context, machineID, id string, req OperationRequest) (OperationReceipt, error) {
	dev, layout, err := g.resolve(ctx, machineID)
	if err != nil {
		return OperationReceipt{}, err
	}
	return layout.submitOperation(ctx, g.inspectRunning(dev), g.runFor(dev.Serial), dev.ID, id, req)
}

func (g *AndroidGuest) QueryOperation(ctx context.Context, machineID, id string) (OperationReceipt, error) {
	dev, layout, err := g.resolve(ctx, machineID)
	if err != nil {
		return OperationReceipt{}, err
	}
	return layout.queryOperation(ctx, g.inspectRunning(dev), g.runFor(dev.Serial), dev.ID, id)
}

func (g *AndroidGuest) CancelOperation(ctx context.Context, machineID, id string) (OperationReceipt, error) {
	dev, layout, err := g.resolve(ctx, machineID)
	if err != nil {
		return OperationReceipt{}, err
	}
	return layout.cancelOperation(ctx, g.inspectRunning(dev), g.runFor(dev.Serial), dev.ID, id)
}

func (g *AndroidGuest) ReadOperationOutput(ctx context.Context, machineID, id, stream string, offset int64, limit int) (OutputChunk, error) {
	dev, layout, err := g.resolve(ctx, machineID)
	if err != nil {
		return OutputChunk{}, err
	}
	return layout.readOperationOutput(ctx, g.inspectRunning(dev), g.runFor(dev.Serial), dev.ID, id, stream, offset, limit)
}

func (g *AndroidGuest) StartTerminal(ctx context.Context, id string, req Command, size TerminalSize) (*ContainerTerminal, error) {
	if len(req.Args) == 0 || req.Args[0] == "" || size.Rows <= 0 || size.Cols <= 0 {
		return nil, errors.New("command and positive terminal size required")
	}
	dev, layout, err := g.resolve(ctx, id)
	if err != nil {
		return nil, err
	}
	proc, err := g.backend.StartGuestInteractive(ctx, dev.Serial, []string{layout.cli, "terminal-worker", "--workspace", layout.workspace})
	if err != nil {
		return nil, fmt.Errorf("%w: start Android guest terminal: %w", ErrOutcomeUnknown, err)
	}
	transport := newADBTerminalTransport(proc)
	return startContainerTerminalWithTransport(ctx, transport, req, size)
}

type adbTerminalTransport struct {
	*pipeProcessTransport
	process  android.Process
	waitCh   chan struct{}
	waitErr  error
	once     sync.Once
	closeErr error
}

func newADBTerminalTransport(process android.Process) *adbTerminalTransport {
	t := &adbTerminalTransport{
		pipeProcessTransport: &pipeProcessTransport{stdin: process.Stdin(), stdout: process.Stdout()},
		process:              process, waitCh: make(chan struct{}),
	}
	t.onTimeout = t.Close
	if stderr := process.Stderr(); stderr != nil {
		go drainAndroidGuestStderr(stderr)
	}
	return t
}

func (t *adbTerminalTransport) ReadFrames(dst *io.PipeWriter) {
	t.pipeProcessTransport.ReadFrames(dst)
	closeAndroidGuestResource(t.stdout)
	t.waitErr = t.process.Wait()
	close(t.waitCh)
}

func (t *adbTerminalTransport) Close() error {
	t.once.Do(func() {
		stdinErr := t.stdin.Close()
		stdoutErr := t.stdout.Close()
		var killErr error
		select {
		case <-t.waitCh:
		default:
			killErr = t.process.Kill()
			if benignAndroidProcessError(killErr) {
				killErr = nil
			}
			if killErr != nil {
				closeAndroidGuestResource(t.stdout)
			}
			<-t.waitCh
		}
		waitErr := t.waitErr
		// If the process finished while Kill raced with exit (including a
		// non-zero ExitError after stdout/stdin closed), discard the benign
		// Kill error (e.g. Windows ERROR_ACCESS_DENIED on TerminateProcess).
		var exitErr *exec.ExitError
		if killErr != nil && (waitErr == nil || errors.As(waitErr, &exitErr)) {
			killErr = nil
		}
		if killErr == nil && errors.As(waitErr, &exitErr) {
			waitErr = nil
		}
		if benignAndroidProcessError(waitErr) {
			waitErr = nil
		}
		if benignAndroidProcessError(stdinErr) {
			stdinErr = nil
		}
		if benignAndroidProcessError(stdoutErr) {
			stdoutErr = nil
		}
		t.closeErr = errors.Join(stdinErr, stdoutErr, killErr, waitErr)
	})
	return t.closeErr
}

func benignAndroidProcessError(err error) bool {
	return err == nil || errors.Is(err, os.ErrProcessDone) || errors.Is(err, os.ErrClosed) || errors.Is(err, io.ErrClosedPipe)
}

func drainAndroidGuestStderr(stderr io.ReadCloser) {
	if _, err := io.Copy(io.Discard, stderr); err != nil {
		closeAndroidGuestResource(stderr)
		return
	}
	closeAndroidGuestResource(stderr)
}

func closeAndroidGuestResource(resource io.Closer) {
	if err := resource.Close(); err != nil && !benignAndroidProcessError(err) {
		return
	}
}
