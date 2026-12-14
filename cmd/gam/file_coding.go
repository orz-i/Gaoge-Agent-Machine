package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

// Like ls/read/write, the guest helpers bind --workspace and pass the path
// after --. JSON stdin keeps patch text out of argv and preserves newlines.
func runCodingFile(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (err error) {
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	workspace := flags.String("workspace", "", "existing trusted local workspace")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 1 {
		return errors.New("exactly one workspace-relative path is required")
	}
	m, err := machine.OpenLocal(*workspace)
	if err != nil {
		return err
	}
	defer func() {
		// Even Join(err, nil) wraps exitStatus, so commandExitCode would append text to the JSON error.
		if closeErr := m.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close local machine: %w", closeErr))
		}
	}()
	// The HTTP API accepts at most 12 MiB of JSON. Re-encoding that request
	// for a guest can expand characters such as '<' into six-byte escapes.
	decoder := json.NewDecoder(io.LimitReader(stdin, 72<<20))
	decoder.DisallowUnknownFields()
	var req any
	if args[0] == "search-files" {
		req = new(v1.SearchFilesRequest)
	} else {
		req = new(v1.PatchFileRequest)
	}
	if err := decoder.Decode(req); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return errors.New("expected one JSON request")
	}
	var response any
	switch req := req.(type) {
	case *v1.SearchFilesRequest:
		req.Path = flags.Arg(0)
		response, err = m.SearchFiles(ctx, *req)
	case *v1.PatchFileRequest:
		req.Path = flags.Arg(0)
		response, err = m.PatchFile(ctx, *req)
	}
	if err != nil {
		if writeErr := json.NewEncoder(stderr).Encode(v1.Error{Code: machine.FileErrorCode(err), Message: err.Error()}); writeErr != nil {
			return errors.Join(err, writeErr)
		}
		return exitStatus(1)
	}
	return json.NewEncoder(stdout).Encode(response)
}
