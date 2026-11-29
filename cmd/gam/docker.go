package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

const dockerUsage = "usage: gam container {workspace-create,workspace-rm,create,info,start,stop,rm,run,ls,read,write,mkdir,rm-file,op-submit,op-query,op-cancel,op-output} [flags]"

func runContainer(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" {
		fmt.Fprintln(stdout, dockerUsage)
		return nil
	}
	action := args[0]
	switch action {
	case "op-submit", "op-query", "op-cancel", "op-output":
		return runContainerOperation(ctx, args, stdin, stdout, stderr)
	}
	flags := flag.NewFlagSet("container "+action, flag.ContinueOnError)
	flags.SetOutput(stderr)
	host := flags.String("docker-host", "", "Docker Engine address (defaults to Docker environment)")
	id := flags.String("id", "", "GAM machine ID")
	image := flags.String("image", "", "preloaded Linux image")
	workspace := flags.String("workspace", "", "GAM workspace volume name")
	nanoCPUs := flags.Int64("nano-cpus", 0, "CPU quota in billionths of a CPU (0: default)")
	memory := flags.Int64("memory", 0, "RAM limit in bytes (0: default)")
	pids := flags.Int64("pids", 0, "process/thread limit (0: default)")
	network := flags.String("network", "", "network mode: none (default) or bridge")
	tmpfs := flags.Int64("tmpfs", 0, "/tmp capacity in bytes (0: default)")
	shm := flags.Int64("shm", 0, "/dev/shm capacity in bytes (0: default)")
	dir := flags.String("dir", ".", "command directory within workspace")
	timeout := flags.Duration("timeout", 0, "operation timeout (0 means none)")
	withInput := flags.Bool("stdin", false, "read bounded stdin before dispatch")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if *timeout < 0 {
		return errors.New("timeout must be nonnegative")
	}
	if *timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *timeout)
		defer cancel()
	}
	switch action {
	case "workspace-create", "workspace-rm", "create", "info", "start", "stop", "rm":
		if flags.NArg() != 0 {
			return errors.New("unexpected positional arguments")
		}
	case "run":
		if flags.NArg() == 0 {
			return errors.New("command required")
		}
	case "ls", "read", "write", "mkdir", "rm-file":
		if flags.NArg() != 1 {
			return errors.New("workspace path required")
		}
	default:
		return fmt.Errorf("unknown container command %q", action)
	}
	d, err := machine.OpenDocker(*host)
	if err != nil {
		return err
	}
	defer d.Close()
	switch action {
	case "workspace-create":
		name, err := d.CreateWorkspace(ctx)
		if name != "" {
			fmt.Fprintln(stdout, name)
		}
		return err
	case "workspace-rm":
		return d.RemoveWorkspace(ctx, *workspace)
	case "create":
		info, err := d.Create(ctx, machine.ContainerConfig{
			Image: *image, Workspace: *workspace, NanoCPUs: *nanoCPUs, Memory: *memory,
			PidsLimit: *pids, NetworkMode: *network, TmpfsSize: *tmpfs, ShmSize: *shm,
		})
		if info.ID != "" {
			if encodeErr := json.NewEncoder(stdout).Encode(info); encodeErr != nil {
				return encodeErr
			}
		}
		return err
	case "info":
		info, err := d.Inspect(ctx, *id)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(info)
	case "start":
		return d.Start(ctx, *id)
	case "stop":
		return d.Stop(ctx, *id)
	case "rm":
		return d.Remove(ctx, *id)
	case "run":
		streams := machine.Streams{Stdout: stdout, Stderr: stderr}
		if *withInput {
			streams.Stdin = stdin
		}
		result, err := d.Run(ctx, *id, machine.Command{Args: flags.Args(), Dir: *dir}, streams)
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
	case "ls":
		entries, err := d.List(ctx, *id, flags.Arg(0))
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(entries)
	case "read":
		_, err := d.Download(ctx, *id, flags.Arg(0), stdout)
		return err
	case "write":
		_, err := d.Upload(ctx, *id, flags.Arg(0), stdin)
		return err
	case "mkdir":
		return d.MkdirAll(ctx, *id, flags.Arg(0))
	case "rm-file":
		return d.RemoveFile(ctx, *id, flags.Arg(0))
	}
	return errors.New("unreachable container command")
}
