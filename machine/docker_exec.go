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
	if len(req.Args) == 0 || req.Args[0] == "" {
		return ContainerResult{}, errors.New("command argv is required")
	}
	dir := req.Dir
	if dir == "" {
		dir = "."
	}
	clean := path.Clean(dir)
	if path.IsAbs(dir) || clean == ".." || strings.HasPrefix(clean, "../") {
		return ContainerResult{}, ErrInvalidPath
	}
	var input []byte
	if streams.Stdin != nil {
		var err error
		input, err = io.ReadAll(io.LimitReader(streams.Stdin, MaxUploadBytes+1))
		if err != nil {
			return ContainerResult{}, err
		}
		if int64(len(input)) > MaxUploadBytes {
			return ContainerResult{}, ErrUploadLimit
		}
	}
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
		Cmd: req.Args, WorkingDir: path.Join(dockerWorkspacePath, clean),
		AttachStdin: streams.Stdin != nil, AttachStdout: true, AttachStderr: true,
	})
	if err != nil {
		return ContainerResult{}, fmt.Errorf("create container exec: %w", err)
	}
	result := ContainerResult{ID: r.ID}
	unknown := func(err error) (ContainerResult, error) {
		return result, fmt.Errorf("%w: exec %s: %w", ErrOutcomeUnknown, r.ID, err)
	}
	attach, err := d.client.ExecAttach(ctx, r.ID, client.ExecAttachOptions{})
	if err != nil {
		return unknown(err)
	}
	defer attach.Close()
	stop := context.AfterFunc(ctx, func() { attach.Close() })
	defer stop()

	var inputDone chan error
	if streams.Stdin != nil {
		inputDone = make(chan error, 1)
		go func() {
			_, err := io.Copy(attach.Conn, bytes.NewReader(input))
			closeErr := attach.CloseWrite()
			inputDone <- errors.Join(err, closeErr)
		}()
		defer func() {
			if inputDone != nil {
				attach.Close()
				<-inputDone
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
	// The output connection can close just before Docker commits the exit
	// status. Consult the daemon, never infer success from EOF.
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	for {
		obs, err := d.client.ExecInspect(ctx, r.ID, client.ExecInspectOptions{})
		if err != nil {
			return unknown(err)
		}
		if obs.ContainerID != c.ID {
			return unknown(errors.New("exec belongs to another machine"))
		}
		if !obs.Running {
			code := obs.ExitCode
			result.ExitCode = &code
			if inputDone != nil {
				// EOF and an observed exit are not evidence that all stdin
				// was delivered. Preserve the exit fact and the input error.
				attach.Close()
				err := <-inputDone
				inputDone = nil
				if err != nil {
					return result, fmt.Errorf("send stdin to exec %s: %w", r.ID, err)
				}
			}
			return result, nil
		}
		select {
		case <-ctx.Done():
			return unknown(ctx.Err())
		case <-deadline.C:
			return unknown(errors.New("Docker has not reported process exit"))
		case <-time.After(25 * time.Millisecond):
		}
	}
}
