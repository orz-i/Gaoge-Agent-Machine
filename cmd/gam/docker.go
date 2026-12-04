package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

const dockerUsage = "usage: gam container {workspace-create,workspace-rm,create,info,start,stop,rm,run,ls,read,write,mkdir,rm-file,op-submit,op-query,op-cancel,op-output} [flags]"

type containerOptions struct {
	runtime   string
	host      string
	wslc      machine.WSLCOptions
	id        string
	config    machine.ContainerConfig
	dir       string
	timeout   time.Duration
	withInput bool
	args      []string
}

func runContainer(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" {
		_, err := fmt.Fprintln(stdout, dockerUsage)
		return err
	}
	action := args[0]
	switch action {
	case "op-submit", "op-query", "op-cancel", "op-output":
		return runContainerOperation(ctx, args, stdin, stdout, stderr)
	}
	opts, err := parseContainerOptions(action, args[1:], stderr)
	if err != nil {
		return err
	}
	if err := validateContainerArgs(action, len(opts.args)); err != nil {
		return err
	}
	return withContainerClient(ctx, opts.runtime, opts.host, opts.wslc, opts.timeout, func(ctx context.Context, d machine.ContainerBackend) error {
		return runContainerAction(ctx, d, action, opts, machine.Streams{Stdin: stdin, Stdout: stdout, Stderr: stderr})
	})
}

// withContainerClient owns the control-call timeout and backend lifetime shared
// by container commands and durable container-operation commands.
func withContainerClient(ctx context.Context, runtime, host string, wslcOpts machine.WSLCOptions, timeout time.Duration, run func(context.Context, machine.ContainerBackend) error) (err error) {
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	var backend machine.ContainerBackend
	switch runtime {
	case "", "docker":
		if wslcOpts.Session != "" || wslcOpts.WorkspaceVHDBytes != 0 || wslcOpts.AllowUnboundedPids {
			return errors.New("WSLC flags require --runtime wslc")
		}
		backend, err = machine.OpenDocker(host)
	case "wslc":
		if host != "" {
			return errors.New("--docker-host cannot be used with --runtime wslc")
		}
		backend, err = machine.OpenWSLC(wslcOpts)
	default:
		return fmt.Errorf("unknown container runtime %q (expected docker or wslc)", runtime)
	}
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := backend.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close container client: %w", closeErr))
		}
	}()
	return run(ctx, backend)
}

func parseContainerOptions(action string, args []string, stderr io.Writer) (containerOptions, error) {
	var opts containerOptions
	flags := flag.NewFlagSet("container "+action, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&opts.runtime, "runtime", "docker", "container runtime: docker (default) or wslc")
	flags.StringVar(&opts.host, "docker-host", "", "Docker Engine address (defaults to Docker environment)")
	flags.StringVar(&opts.wslc.Session, "wslc-session", "", "optional WSLC session name (--runtime wslc)")
	flags.Int64Var(&opts.wslc.WorkspaceVHDBytes, "wslc-workspace-vhd-bytes", 0, "optional hard disk quota in bytes for WSLC VHD workspace")
	flags.BoolVar(&opts.wslc.AllowUnboundedPids, "wslc-allow-unbounded-pids", false, "explicitly accept that WSLC root workloads have no enforced process limit")
	flags.StringVar(&opts.id, "id", "", "GAM machine ID")
	flags.StringVar(&opts.config.Image, "image", "", "preloaded Linux image")
	flags.StringVar(&opts.config.Workspace, "workspace", "", "GAM workspace volume name")
	flags.Int64Var(&opts.config.NanoCPUs, "nano-cpus", 0, "CPU quota in billionths of a CPU (0: default)")
	flags.Int64Var(&opts.config.Memory, "memory", 0, "RAM limit in bytes (0: default)")
	flags.Int64Var(&opts.config.PidsLimit, "pids", 0, "process/thread limit (0: default)")
	flags.StringVar(&opts.config.NetworkMode, "network", "", "network mode: none (default) or bridge")
	flags.Int64Var(&opts.config.TmpfsSize, "tmpfs", 0, "/tmp capacity in bytes (0: default)")
	flags.Int64Var(&opts.config.ShmSize, "shm", 0, "/dev/shm capacity in bytes (0: default)")
	flags.StringVar(&opts.dir, "dir", ".", "command directory within workspace")
	flags.DurationVar(&opts.timeout, "timeout", 0, "operation timeout (0 means none)")
	flags.BoolVar(&opts.withInput, "stdin", false, "read bounded stdin before dispatch")
	if err := flags.Parse(args); err != nil {
		return opts, err
	}
	if opts.timeout < 0 {
		return opts, errors.New("timeout must be nonnegative")
	}
	opts.args = flags.Args()
	return opts, nil
}

func validateContainerArgs(action string, count int) error {
	switch action {
	case "workspace-create", "workspace-rm", "create", "info", "start", "stop", "rm":
		if count != 0 {
			return errors.New("unexpected positional arguments")
		}
	case "run":
		if count == 0 {
			return errors.New("command required")
		}
	case "ls", "read", "write", "mkdir", "rm-file":
		if count != 1 {
			return errors.New("workspace path required")
		}
	default:
		return fmt.Errorf("unknown container command %q", action)
	}
	return nil
}

func runContainerAction(ctx context.Context, d machine.ContainerBackend, action string, opts containerOptions, streams machine.Streams) error {
	switch action {
	case "workspace-create":
		name, err := d.CreateWorkspace(ctx)
		if name != "" {
			_, writeErr := fmt.Fprintln(streams.Stdout, name)
			return errors.Join(err, writeErr)
		}
		return err
	case "workspace-rm":
		return d.RemoveWorkspace(ctx, opts.config.Workspace)
	case "create":
		info, err := d.Create(ctx, opts.config)
		if info.ID != "" {
			return errors.Join(err, json.NewEncoder(streams.Stdout).Encode(info))
		}
		return err
	case "info":
		info, err := d.Inspect(ctx, opts.id)
		if err != nil {
			return err
		}
		return json.NewEncoder(streams.Stdout).Encode(info)
	case "start":
		return d.Start(ctx, opts.id)
	case "stop":
		return d.Stop(ctx, opts.id)
	case "rm":
		return d.Remove(ctx, opts.id)
	case "run":
		return runContainerProcess(ctx, d, opts, streams)
	default:
		return runContainerFile(ctx, d, action, opts.id, opts.args[0], streams.Stdin, streams.Stdout)
	}
}

func runContainerProcess(ctx context.Context, d machine.ContainerBackend, opts containerOptions, streams machine.Streams) error {
	if !opts.withInput {
		streams.Stdin = nil
	}
	result, err := d.Run(ctx, opts.id, machine.Command{Args: opts.args, Dir: opts.dir}, streams)
	if err != nil {
		return err
	}
	if result.ExitCode == nil {
		return machine.ErrOutcomeUnknown
	}
	if *result.ExitCode == 0 {
		return nil
	}
	if *result.ExitCode < 0 {
		return fmt.Errorf("container process terminated: exit %d", *result.ExitCode)
	}
	return exitStatus(*result.ExitCode)
}

func runContainerFile(ctx context.Context, d machine.ContainerBackend, action, id, name string, stdin io.Reader, stdout io.Writer) error {
	switch action {
	case "ls":
		entries, err := d.List(ctx, id, name)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(entries)
	case "read":
		_, err := d.Download(ctx, id, name, stdout)
		return err
	case "write":
		_, err := d.Upload(ctx, id, name, stdin)
		return err
	case "mkdir":
		return d.MkdirAll(ctx, id, name)
	case "rm-file":
		return d.RemoveFile(ctx, id, name)
	}
	return errors.New("unreachable container command")
}
