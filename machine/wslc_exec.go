package machine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
)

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
