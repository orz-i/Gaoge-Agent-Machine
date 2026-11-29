package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

const version = "0.1.0-dev"

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" {
		fmt.Fprintln(stdout, "usage: gam version | info --workspace DIR | {ls,read,write,mkdir,rm} --workspace DIR PATH")
		return nil
	}
	switch args[0] {
	case "version":
		fmt.Fprintln(stdout, version)
		return nil
	case "info", "ls", "read", "write", "mkdir", "rm":
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	workspace := flags.String("workspace", "", "existing trusted local workspace")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	want := 1
	if args[0] == "info" {
		want = 0
	}
	if flags.NArg() != want {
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
	}
	return errors.New("unreachable command")
}
