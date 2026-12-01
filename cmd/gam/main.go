package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

const version = "0.3.0-rc.3"

type exitStatus int

func (e exitStatus) Error() string { return fmt.Sprintf("process exit status %d", e) }

func main() {
	// On Windows, Go delivers Ctrl+C/Ctrl+Break as os.Interrupt and console
	// close, logoff and shutdown events as syscall.SIGTERM.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		var status exitStatus
		if errors.As(err, &status) {
			os.Exit(int(status))
		}
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) > 0 {
		switch args[0] {
		case "serve":
			return runServe(ctx, args[1:], stdout, stderr)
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
		}
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" {
		fmt.Fprintln(stdout, "usage: gam version | serve ... | container ... | operation ... | info --workspace DIR | {ls,read,write,mkdir,rm} --workspace DIR PATH | {run,tty} --workspace DIR [--dir DIR] [--timeout 5s] -- COMMAND [ARG...]")
		return nil
	}
	switch args[0] {
	case "version":
		fmt.Fprintln(stdout, version)
		return nil
	case "info", "ls", "read", "write", "mkdir", "rm", "run", "tty":
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	workspace := flags.String("workspace", "", "existing trusted local workspace")
	dir := flags.String("dir", ".", "command directory within workspace")
	timeout := flags.Duration("timeout", 0, "command timeout (0 means none)")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	want := 1
	if args[0] == "info" {
		want = 0
	}
	if args[0] == "run" || args[0] == "tty" {
		if flags.NArg() < 1 || *timeout < 0 {
			return errors.New("command required and timeout must be nonnegative")
		}
	} else if flags.NArg() != want {
		return errors.New("incorrect number of positional arguments")
	}
	m, err := machine.OpenLocal(*workspace)
	if err != nil {
		return err
	}
	defer m.Close()
	name := flags.Arg(0)
	switch args[0] {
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
	case "run", "tty":
		if *timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, *timeout)
			defer cancel()
		}
		command := machine.Command{Args: flags.Args(), Dir: *dir}
		if args[0] == "tty" {
			return interactiveTerminal(ctx, m, command, stdin, stdout)
		}
		result, err := m.Run(ctx, command, machine.Streams{Stdin: stdin, Stdout: stdout, Stderr: stderr})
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
	return errors.New("unreachable command")
}
