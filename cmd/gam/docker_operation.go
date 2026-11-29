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

func runContainerOperation(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	action := args[0]
	flags := flag.NewFlagSet("container "+action, flag.ContinueOnError)
	flags.SetOutput(stderr)
	host := flags.String("docker-host", "", "Docker Engine address")
	mid := flags.String("id", "", "GAM machine ID")
	id := flags.String("operation-id", "", "stable operation ID")
	dir := flags.String("dir", ".", "relative working directory")
	stream := flags.String("stream", "stdout", "stdout or stderr")
	offset := flags.Int64("offset", 0, "output byte offset")
	limit := flags.Int("limit", machine.MaxOutputChunk, "maximum output bytes")
	timeout := flags.Duration("timeout", 0, "control call timeout")
	withInput := flags.Bool("stdin", false, "read bounded input before submission")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if *mid == "" || *id == "" {
		return errors.New("machine ID and operation ID required")
	}
	if *timeout < 0 {
		return errors.New("timeout must be nonnegative")
	}
	if *timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, *timeout)
		defer cancel()
	}
	if action != "op-submit" && flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	d, err := machine.OpenDocker(*host)
	if err != nil {
		return err
	}
	defer d.Close()
	encode := func(r machine.OperationReceipt, e error) error {
		if r.ID != "" {
			if err := json.NewEncoder(stdout).Encode(r); err != nil {
				return err
			}
		}
		return e
	}
	switch action {
	case "op-submit":
		req, err := operationRequest(flags, *dir, *withInput, false, stdin)
		if err != nil {
			return err
		}
		r, err := d.SubmitOperation(ctx, *mid, *id, req)
		return encode(r, err)
	case "op-query":
		r, err := d.QueryOperation(ctx, *mid, *id)
		return encode(r, err)
	case "op-cancel":
		r, err := d.CancelOperation(ctx, *mid, *id)
		return encode(r, err)
	case "op-output":
		chunk, err := d.ReadOperationOutput(ctx, *mid, *id, *stream, *offset, *limit)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(chunk)
	}
	return fmt.Errorf("unknown container operation command %q", action)
}
