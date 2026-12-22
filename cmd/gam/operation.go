package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

const operationUsage = "usage: gam operation {submit,query,cancel,output} --state-dir DIR --workspace DIR --id ID [flags] [-- COMMAND ...]"

// Allow the base64 encoding of 8 MiB stdin plus command metadata. This bound
// stays independent of the file upload limit.
const maxOperationRequestBytes = 12 << 20

type operationOptions struct {
	config      machine.OperationConfig
	id          string
	guestGen    bool
	dir         string
	stream      string
	offset      int64
	limit       int
	timeout     time.Duration
	withInput   bool
	requestJSON bool
}

func operationRequest(flags *flag.FlagSet, dir string, input, requestJSON bool, stdin io.Reader) (machine.OperationRequest, error) {
	var req machine.OperationRequest
	if requestJSON {
		if flags.NArg() != 0 || input {
			return req, errors.New("request JSON cannot be combined with argv or --stdin")
		}
		data, err := io.ReadAll(io.LimitReader(stdin, maxOperationRequestBytes+1))
		if err != nil {
			return req, err
		}
		if len(data) > maxOperationRequestBytes {
			return req, machine.ErrUploadLimit
		}
		err = json.Unmarshal(data, &req)
		return req, err
	}
	req.Commands = []machine.Command{{Args: flags.Args(), Dir: dir}}
	if input {
		data, err := io.ReadAll(io.LimitReader(stdin, machine.MaxOperationInput+1))
		if err != nil {
			return req, err
		}
		if len(data) > machine.MaxOperationInput {
			return req, machine.ErrUploadLimit
		}
		req.Input = data
	}
	return req, nil
}

func runOperation(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" {
		_, err := fmt.Fprintln(stdout, operationUsage)
		return err
	}
	action := args[0]
	opts, flags, err := parseOperationOptions(action, args[1:], stderr)
	if err != nil {
		return err
	}
	if opts.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, opts.timeout)
		defer cancel()
	}
	s, err := openOperationStore(opts)
	if err != nil {
		return err
	}
	return runOperationAction(ctx, s, action, opts, flags, stdin, stdout)
}

func parseOperationOptions(action string, args []string, stderr io.Writer) (operationOptions, *flag.FlagSet, error) {
	var opts operationOptions
	flags := flag.NewFlagSet("operation "+action, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&opts.config.StateDir, "state-dir", "", "private state directory outside workspace")
	flags.StringVar(&opts.config.Workspace, "workspace", "", "trusted workspace")
	flags.StringVar(&opts.id, "id", "", "stable operation ID")
	flags.StringVar(&opts.config.MachineID, "machine-id", "", "external machine ID (guest internal)")
	flags.StringVar(&opts.config.Generation, "generation", "", "external machine generation (guest internal)")
	flags.BoolVar(&opts.guestGen, "guest-generation", false, "resolve generation inside the Linux guest")
	flags.StringVar(&opts.dir, "dir", ".", "relative working directory")
	flags.StringVar(&opts.stream, "stream", "stdout", "stdout or stderr")
	flags.Int64Var(&opts.offset, "offset", 0, "output byte offset")
	flags.IntVar(&opts.limit, "limit", machine.MaxOutputChunk, "maximum output bytes")
	flags.DurationVar(&opts.timeout, "timeout", 0, "control call timeout")
	flags.BoolVar(&opts.withInput, "stdin", false, "read bounded input before submission")
	flags.BoolVar(&opts.requestJSON, "request-json", false, "read operation request JSON (guest internal)")
	if err := flags.Parse(args); err != nil {
		return opts, flags, err
	}
	if opts.timeout < 0 {
		return opts, flags, errors.New("timeout must be nonnegative")
	}
	switch action {
	case "submit":
	case "query", "cancel", "output":
		if flags.NArg() != 0 {
			return opts, flags, errors.New("unexpected positional arguments")
		}
	default:
		return opts, flags, fmt.Errorf("unknown operation command %q", action)
	}
	return opts, flags, nil
}

func openOperationStore(opts operationOptions) (*machine.Operations, error) {
	worker, err := os.Executable()
	if err != nil {
		return nil, err
	}
	opts.config.WorkerPath = worker
	if opts.guestGen {
		if opts.config.MachineID == "" || opts.config.Generation != "" {
			return nil, errors.New("guest generation requires machine ID and no explicit generation")
		}
		opts.config.Generation, err = guestGeneration()
		if err != nil {
			return nil, err
		}
	}
	return machine.OpenOperations(opts.config)
}

func runOperationAction(ctx context.Context, s *machine.Operations, action string, opts operationOptions, flags *flag.FlagSet, stdin io.Reader, stdout io.Writer) error {
	switch action {
	case "submit":
		req, err := operationRequest(flags, opts.dir, opts.withInput, opts.requestJSON, stdin)
		if err != nil {
			return err
		}
		r, err := s.Submit(ctx, opts.id, req)
		return writeOperationReceipt(stdout, r, err)
	case "query":
		r, err := s.Query(opts.id)
		return writeOperationReceipt(stdout, r, err)
	case "cancel":
		r, err := s.Cancel(ctx, opts.id)
		return writeOperationReceipt(stdout, r, err)
	case "output":
		chunk, err := s.ReadOutput(opts.id, opts.stream, opts.offset, opts.limit)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(chunk)
	}
	return errors.New("unreachable operation command")
}

func writeOperationReceipt(stdout io.Writer, receipt machine.OperationReceipt, err error) error {
	if receipt.ID != "" {
		if writeErr := json.NewEncoder(stdout).Encode(receipt); writeErr != nil {
			return errors.Join(err, writeErr)
		}
	}
	return err
}

// Derive the generation at the point of execution, inside the actual
// guest. A host-side inspect can become stale across a concurrent restart.
// Boot ID, PID namespace identity and PID 1 start ticks form an opaque token.
func guestGeneration() (string, error) {
	if runtime.GOOS != "linux" {
		return "", errors.New("guest generation requires Linux")
	}
	stat, err := os.ReadFile("/proc/1/stat")
	if err != nil {
		return "", err
	}
	end := strings.LastIndex(string(stat), ")")
	if end < 0 {
		return "", errors.New("invalid guest PID 1 stat")
	}
	fields := strings.Fields(string(stat[end+1:]))
	if len(fields) < 20 {
		return "", errors.New("guest PID 1 start time unavailable")
	}
	if _, err = strconv.ParseUint(fields[19], 10, 64); err != nil {
		return "", err
	}
	ns, err := os.Readlink("/proc/1/ns/pid")
	if err != nil {
		return "", err
	}
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(boot)) + ":" + ns + ":" + fields[19], nil
}

func runOperationWorker(args []string) error {
	flags := flag.NewFlagSet("operation-worker", flag.ContinueOnError)
	root := flags.String("state-dir", "", "private operation state directory")
	id := flags.String("id", "", "operation ID")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *root == "" || flags.NArg() != 0 {
		return errors.New("invalid worker arguments")
	}
	lock, err := inheritedWorkerLock()
	if err != nil {
		return err
	}
	return machine.RunOperationWorker(*root, *id, lock)
}
