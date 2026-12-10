package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http/httputil"
	"os"
	"os/signal"
	"syscall"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

const version = "0.4.0"

type exitStatus int

func (e exitStatus) Error() string { return fmt.Sprintf("process exit status %d", e) }
func (e exitStatus) exitCode() int { return int(e) }

func main() {
	os.Exit(mainExitCode())
}

func mainExitCode() int {
	// On Windows, Go delivers Ctrl+C/Ctrl+Break as os.Interrupt and console
	// close, logoff and shutdown events as syscall.SIGTERM.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return commandExitCode(run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr), os.Stderr)
}

func commandExitCode(err error, stderr io.Writer) int {
	if err == nil {
		return 0
	}
	// A direct process status is silent. Wrapped statuses can carry cleanup
	// failures, which must be diagnosed while preserving the process exit code.
	if status, ok := err.(interface{ exitCode() int }); ok {
		return status.exitCode()
	}
	code := 1
	var status exitStatus
	if errors.As(err, &status) {
		code = int(status)
	}
	// There is no further diagnostic channel if writing stderr itself fails.
	fmt.Fprintln(stderr, err) //nolint:errcheck // Best effort final diagnostic; the command already exits with a failure status.
	return code
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" {
		_, err := fmt.Fprintln(stdout, "usage: gam version | serve ... | connect [--local-only] ... | daemon <install|start|stop|restart|uninstall|status> ... | container ... | operation ... | info --workspace DIR | {ls,read,write,mkdir,rm,search-files,patch-file} --workspace DIR PATH | {run,tty} --workspace DIR [--dir DIR] [--timeout 5s] -- COMMAND [ARG...]")
		return err
	}
	switch args[0] {
	case "serve":
		return runServe(ctx, args[1:], stdout, stderr)
	case "connect":
		return runConnect(ctx, args[1:], stdout, stderr)
	case "daemon":
		return runDaemon(ctx, args[1:], stdout, stderr)
	case "search-files", "patch-file":
		return runCodingFile(ctx, args, stdin, stdout, stderr)
	case "container":
		return runContainer(ctx, args[1:], stdin, stdout, stderr)
	case "operation":
		return runOperation(ctx, args[1:], stdin, stdout, stderr)
	case "operation-worker":
		return runOperationWorker(args[1:])
	case "terminal-worker":
		if len(args) != 1 {
			return errors.New("invalid guest terminal arguments")
		}
		return machine.RunGuestTerminal(ctx, stdin, stdout)
	case "version":
		_, err := fmt.Fprintln(stdout, version)
		return err
	case "info", "ls", "read", "write", "mkdir", "rm", "run", "tty":
		return runLocal(ctx, args, stdin, stdout, stderr)
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func runLocal(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) (err error) {
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	workspace := flags.String("workspace", "", "existing trusted local workspace")
	dir := flags.String("dir", ".", "command directory within workspace")
	timeout := flags.Duration("timeout", 0, "command timeout (0 means none)")
	var maxUploadBytes int64
	var chunked bool
	var resultJSON bool
	var ifMatchSHA256 string
	if args[0] == "write" {
		flags.Int64Var(&maxUploadBytes, "max-upload-bytes", machine.MaxUploadBytes, "file upload limit in bytes (maximum: 512 MiB)")
		flags.BoolVar(&chunked, "chunked", false, "decode a framed guest upload (guest internal)")
		flags.BoolVar(&resultJSON, "result-json", false, "return upload bytes and SHA-256 as JSON")
		flags.StringVar(&ifMatchSHA256, "if-match-sha256", "", "require the current file SHA-256 before replacing it")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if err := validateLocalArguments(args[0], flags.NArg(), *timeout < 0); err != nil {
		return err
	}
	m, err := machine.OpenLocal(*workspace)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := m.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close local machine: %w", closeErr))
		}
	}()
	if args[0] == "run" || args[0] == "tty" {
		if *timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, *timeout)
			defer cancel()
		}
		return runLocalProcess(ctx, m, args[0], machine.Command{Args: flags.Args(), Dir: *dir}, machine.Streams{Stdin: stdin, Stdout: stdout, Stderr: stderr})
	}
	if args[0] == "write" {
		if chunked {
			stdin = httputil.NewChunkedReader(stdin)
		}
		return runLocalUpload(m, flags.Arg(0), stdin, machine.UploadOptions{MaxBytes: maxUploadBytes, IfMatchSHA256: ifMatchSHA256}, resultJSON, stdout, stderr)
	}
	return runLocalFile(m, args[0], flags.Arg(0), stdin, stdout)
}

func runLocalUpload(m *machine.Local, name string, src io.Reader, opts machine.UploadOptions, resultJSON bool, stdout, stderr io.Writer) error {
	n, digest, err := m.UploadWithOptions(name, src, opts)
	if err != nil && resultJSON {
		if writeErr := json.NewEncoder(stderr).Encode(v1.Error{Code: machine.FileErrorCode(err), Message: err.Error()}); writeErr != nil {
			return errors.Join(err, writeErr)
		}
		return exitStatus(1)
	}
	if err != nil || !resultJSON {
		return err
	}
	return json.NewEncoder(stdout).Encode(v1.Transfer{Bytes: n, SHA256: digest})
}

func validateLocalArguments(action string, count int, negativeTimeout bool) error {
	if action == "run" || action == "tty" {
		if count < 1 || negativeTimeout {
			return errors.New("command required and timeout must be nonnegative")
		}
		return nil
	}
	want := 1
	if action == "info" {
		want = 0
	}
	if count != want {
		return errors.New("incorrect number of positional arguments")
	}
	return nil
}

func runLocalFile(m *machine.Local, action, name string, stdin io.Reader, stdout io.Writer) error {
	switch action {
	case "info":
		return json.NewEncoder(stdout).Encode(m.Info())
	case "ls":
		entries, err := m.List(name)
		if err != nil {
			return err
		}
		return json.NewEncoder(stdout).Encode(entries)
	case "read":
		_, err := m.Download(name, stdout)
		return err
	case "write":
		_, err := m.Upload(name, stdin)
		return err
	case "mkdir":
		return m.MkdirAll(name)
	case "rm":
		return m.Remove(name)
	}
	return errors.New("unreachable command")
}

func runLocalProcess(ctx context.Context, m *machine.Local, action string, command machine.Command, streams machine.Streams) error {
	if action == "tty" {
		return interactiveTerminal(ctx, m, command, streams.Stdin, streams.Stdout)
	}
	result, err := m.Run(ctx, command, streams)
	if err != nil {
		return err
	}
	if result.ExitCode == 0 {
		return nil
	}
	if result.ExitCode < 0 {
		return fmt.Errorf("process terminated: %s (cancelled=%t)", result.Signal, result.Cancelled)
	}
	return exitStatus(result.ExitCode)
}
