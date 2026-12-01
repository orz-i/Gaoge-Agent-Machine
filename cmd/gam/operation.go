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

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

const operationUsage = "usage: gam operation {submit,query,cancel,output} --state-dir DIR --workspace DIR --id ID [flags] [-- COMMAND ...]"

func operationRequest(flags *flag.FlagSet, dir string, input, requestJSON bool, stdin io.Reader) (machine.OperationRequest, error) {
	var req machine.OperationRequest
	if requestJSON {
		if flags.NArg() != 0 || input {
			return req, errors.New("request JSON cannot be combined with argv or --stdin")
		}
		data, err := io.ReadAll(io.LimitReader(stdin, machine.MaxUploadBytes+1))
		if err != nil {
			return req, err
		}
		if int64(len(data)) > machine.MaxUploadBytes {
			return req, machine.ErrUploadLimit
		}
		err = json.Unmarshal(data, &req)
		return req, err
	}
	req.Command = machine.Command{Args: flags.Args(), Dir: dir}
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
		fmt.Fprintln(stdout, operationUsage)
		return nil
	}
	action := args[0]
	flags := flag.NewFlagSet("operation "+action, flag.ContinueOnError)
	flags.SetOutput(stderr)
	state := flags.String("state-dir", "", "private state directory outside workspace")
	workspace := flags.String("workspace", "", "trusted workspace")
	id := flags.String("id", "", "stable operation ID")
	mid := flags.String("machine-id", "", "external machine ID (guest internal)")
	gen := flags.String("generation", "", "external machine generation (guest internal)")
	guestGen := flags.Bool("guest-generation", false, "resolve generation inside the Linux guest")
	dir := flags.String("dir", ".", "relative working directory")
	stream := flags.String("stream", "stdout", "stdout or stderr")
	offset := flags.Int64("offset", 0, "output byte offset")
	limit := flags.Int("limit", machine.MaxOutputChunk, "maximum output bytes")
	timeout := flags.Duration("timeout", 0, "control call timeout")
	withInput := flags.Bool("stdin", false, "read bounded input before submission")
	requestJSON := flags.Bool("request-json", false, "read operation request JSON (guest internal)")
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
	case "submit":
	case "query", "cancel", "output":
		if flags.NArg() != 0 {
			return errors.New("unexpected positional arguments")
		}
	default:
		return fmt.Errorf("unknown operation command %q", action)
	}
	worker, err := os.Executable()
	if err != nil {
		return err
	}
	if *guestGen {
		if *mid == "" || *gen != "" {
			return errors.New("guest generation requires machine ID and no explicit generation")
		}
		*gen, err = guestGeneration()
		if err != nil {
			return err
		}
	}
	s, err := machine.OpenOperations(machine.OperationConfig{StateDir: *state, Workspace: *workspace, WorkerPath: worker, MachineID: *mid, Generation: *gen})
	if err != nil {
		return err
	}
	encode := func(r machine.OperationReceipt, e error) error {
		if r.ID != "" {
			if err := json.NewEncoder(stdout).Encode(r); err != nil {
				return err
			}
		}
		return e
	}
	switch action {
	case "submit":
		req, err := operationRequest(flags, *dir, *withInput, *requestJSON, stdin)
		if err != nil {
			return err
		}
		r, err := s.Submit(ctx, *id, req)
		return encode(r, err)
	case "query":
		r, err := s.Query(*id)
		return encode(r, err)
	case "cancel":
		r, err := s.Cancel(ctx, *id)
		return encode(r, err)
	case "output":
		chunk, err := s.ReadOutput(*id, *stream, *offset, *limit)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(chunk)
	}
	return errors.New("unreachable operation command")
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
