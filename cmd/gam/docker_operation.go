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

type containerOperationOptions struct {
	runtime   string
	host      string
	wslc      machine.WSLCOptions
	machineID string
	id        string
	dir       string
	stream    string
	offset    int64
	limit     int
	timeout   time.Duration
	withInput bool
}

func parseContainerOperationOptions(action string, args []string, stderr io.Writer) (containerOperationOptions, *flag.FlagSet, error) {
	var opts containerOperationOptions
	flags := flag.NewFlagSet("container "+action, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&opts.runtime, "runtime", "docker", "container runtime: docker (default) or wslc")
	flags.StringVar(&opts.host, "docker-host", "", "Docker Engine address")
	flags.StringVar(&opts.wslc.Session, "wslc-session", "", "optional WSLC session name (--runtime wslc)")
	flags.BoolVar(&opts.wslc.AllowUnboundedPids, "wslc-allow-unbounded-pids", false, "explicitly accept that WSLC root workloads have no enforced process limit")
	flags.StringVar(&opts.machineID, "id", "", "GAM machine ID")
	flags.StringVar(&opts.id, "operation-id", "", "stable operation ID")
	flags.StringVar(&opts.dir, "dir", ".", "relative working directory")
	flags.StringVar(&opts.stream, "stream", "stdout", "stdout or stderr")
	flags.Int64Var(&opts.offset, "offset", 0, "output byte offset")
	flags.IntVar(&opts.limit, "limit", machine.MaxOutputChunk, "maximum output bytes")
	flags.DurationVar(&opts.timeout, "timeout", 0, "control call timeout")
	flags.BoolVar(&opts.withInput, "stdin", false, "read bounded input before submission")
	if err := flags.Parse(args); err != nil {
		return opts, flags, err
	}
	if opts.machineID == "" || opts.id == "" {
		return opts, flags, errors.New("machine ID and operation ID required")
	}
	if opts.timeout < 0 {
		return opts, flags, errors.New("timeout must be nonnegative")
	}
	if action != "op-submit" && flags.NArg() != 0 {
		return opts, flags, errors.New("unexpected positional arguments")
	}
	return opts, flags, nil
}

func runContainerOperation(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	action := args[0]
	opts, flags, err := parseContainerOperationOptions(action, args[1:], stderr)
	if err != nil {
		return err
	}
	return withContainerClient(ctx, opts.runtime, opts.host, opts.wslc, opts.timeout, func(ctx context.Context, d machine.ContainerBackend) error {
		switch action {
		case "op-submit":
			req, err := operationRequest(flags, opts.dir, opts.withInput, false, stdin)
			if err != nil {
				return err
			}
			r, err := d.SubmitOperation(ctx, opts.machineID, opts.id, req)
			return writeOperationReceipt(stdout, r, err)
		case "op-query":
			r, err := d.QueryOperation(ctx, opts.machineID, opts.id)
			return writeOperationReceipt(stdout, r, err)
		case "op-cancel":
			r, err := d.CancelOperation(ctx, opts.machineID, opts.id)
			return writeOperationReceipt(stdout, r, err)
		case "op-output":
			chunk, err := d.ReadOperationOutput(ctx, opts.machineID, opts.id, opts.stream, opts.offset, opts.limit)
			if err != nil {
				return err
			}
			return json.NewEncoder(stdout).Encode(chunk)
		}
		return fmt.Errorf("unknown container operation command %q", action)
	})
}
