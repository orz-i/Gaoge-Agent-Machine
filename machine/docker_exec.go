package machine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/client"
)

// ContainerResult records a Docker exec identity and an observed exit code.
// A nil ExitCode means the outcome is not known. Transport cancellation is
// not evidence of cancellation of the process inside the container.
type ContainerResult struct {
	ID       string `json:"id"`
	ExitCode *int   `json:"exit_code,omitempty"`
}

var ErrOutcomeUnknown = errors.New("container process outcome unknown")

// Run executes argv inside a running container. Output is streamed; optional
// input is bounded and read before dispatch so a blocked caller reader cannot
// strand a background input copier. Operation reconciliation and per-process
// cancellation belong to GAM-07, not to the transport connection.
func (d *Docker) Run(ctx context.Context, id string, req Command, streams Streams) (ContainerResult, error) {
	workdir, input, err := prepareContainerExec(req, streams.Stdin)
	if err != nil {
		return ContainerResult{}, err
	}
	if streams.Stdin != nil {
		streams.Stdin = bytes.NewReader(input)
	}
	return d.runContainerCommand(ctx, id, req, workdir, streams)
}

// runGuest streams internally constructed guest requests. File streams carry
// explicit completion framing; operation requests are normalized before here.
func (d *Docker) runGuest(ctx context.Context, id string, req Command, streams Streams) (ContainerResult, error) {
	workdir, err := containerWorkdir(req)
	if err != nil {
		return ContainerResult{}, err
	}
	return d.runContainerCommand(ctx, id, req, workdir, streams)
}

func (d *Docker) runContainerCommand(ctx context.Context, id string, req Command, workdir string, streams Streams) (ContainerResult, error) {
	if err := ctx.Err(); err != nil {
		return ContainerResult{}, err
	}
	c, err := d.inspectOwned(ctx, id)
	if err != nil {
		return ContainerResult{}, err
	}
	if c.State == nil || c.State.Status != "running" {
		return ContainerResult{}, errors.New("machine is not running")
	}
	r, err := d.client.ExecCreate(ctx, c.ID, client.ExecCreateOptions{
		Cmd: req.Args, WorkingDir: workdir,
		AttachStdin: streams.Stdin != nil, AttachStdout: true, AttachStderr: true,
	})
	if err != nil {
		return ContainerResult{}, fmt.Errorf("create container exec: %w", dockerError(err))
	}
	return d.runContainerExec(ctx, c.ID, r.ID, streams)
}

func containerWorkdir(req Command) (string, error) {
	if len(req.Args) == 0 || req.Args[0] == "" {
		return "", errors.New("command argv is required")
	}
	dir := req.Dir
	if dir == "" {
		dir = "."
	}
	clean := path.Clean(dir)
	if path.IsAbs(dir) || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", ErrInvalidPath
	}
	return path.Join(dockerWorkspacePath, clean), nil
}

func prepareContainerExec(req Command, stdin io.Reader) (string, []byte, error) {
	workdir, err := containerWorkdir(req)
	if err != nil {
		return "", nil, err
	}
	var input []byte
	if stdin != nil {
		input, err = io.ReadAll(io.LimitReader(stdin, MaxOperationInput+1))
		if err != nil {
			return "", nil, err
		}
		if len(input) > MaxOperationInput {
			return "", nil, ErrUploadLimit
		}
	}
	return workdir, input, nil
}

func (d *Docker) runContainerExec(ctx context.Context, machineID, execID string, streams Streams) (result ContainerResult, err error) {
	result = ContainerResult{ID: execID}
	unknown := func(err error) (ContainerResult, error) {
		return result, fmt.Errorf("%w: exec %s: %w", ErrOutcomeUnknown, execID, err)
	}
	attach, err := d.client.ExecAttach(ctx, execID, client.ExecAttachOptions{})
	if err != nil {
		return unknown(dockerError(err))
	}
	defer attach.Close()
	stop := context.AfterFunc(ctx, func() { attach.Close() })
	defer stop()

	var inputDone chan error
	if streams.Stdin != nil {
		inputDone = make(chan error, 1)
		go func() {
			_, err := io.Copy(attach.Conn, streams.Stdin)
			closeErr := attach.CloseWrite()
			inputDone <- errors.Join(err, closeErr)
		}()
		defer func() {
			if inputDone != nil {
				attach.Close()
				if inputErr := <-inputDone; inputErr != nil {
					err = errors.Join(err, fmt.Errorf("send stdin to exec %s: %w", execID, inputErr))
				}
			}
		}()
	}
	stdout, stderr := streams.Stdout, streams.Stderr
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	if _, err := stdcopy.StdCopy(stdout, stderr, attach.Reader); err != nil {
		return unknown(err)
	}
	if err := ctx.Err(); err != nil {
		return unknown(err)
	}
	code, err := d.waitContainerExec(ctx, machineID, execID)
	if err != nil {
		return unknown(err)
	}
	result.ExitCode = &code
	if inputDone != nil {
		// EOF and an observed exit are not evidence that all stdin
		// was delivered. Preserve the exit fact and the input error.
		attach.Close()
		err := <-inputDone
		inputDone = nil
		if err != nil {
			return result, fmt.Errorf("send stdin to exec %s: %w", execID, err)
		}
	}
	return result, nil
}

func (d *Docker) waitContainerExec(ctx context.Context, machineID, execID string) (int, error) {
	// The output connection can close just before Docker commits the exit
	// status. Consult the daemon, never infer success from EOF.
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	for {
		obs, err := d.client.ExecInspect(ctx, execID, client.ExecInspectOptions{})
		if err != nil {
			return 0, dockerError(err)
		}
		if obs.ContainerID != machineID {
			return 0, errors.New("exec belongs to another machine")
		}
		if !obs.Running {
			return obs.ExitCode, nil
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-deadline.C:
			return 0, errors.New("Docker has not reported process exit")
		case <-time.After(25 * time.Millisecond):
		}
	}
}
