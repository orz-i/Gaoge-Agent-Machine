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
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" {
		fmt.Fprintln(stdout, "usage: gam version | info --workspace DIR")
		return nil
	}
	switch args[0] {
	case "version":
		fmt.Fprintln(stdout, version)
		return nil
	case "info":
		flags := flag.NewFlagSet("info", flag.ContinueOnError)
		flags.SetOutput(stderr)
		workspace := flags.String("workspace", "", "existing trusted local workspace")
		if err := flags.Parse(args[1:]); err != nil {
			return err
		}
		if flags.NArg() != 0 {
			return errors.New("unexpected positional arguments")
		}
		m, err := machine.OpenLocal(*workspace)
		if err != nil {
			return err
		}
		defer m.Close()
		return json.NewEncoder(stdout).Encode(m.Info())
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}
