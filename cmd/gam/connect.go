package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/server"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/tunnel"
)

type connectOptions struct {
	serverURL, pair, credentialsFile, workspace, stateDir, name string
	allowInsecure                                               bool
}

func parseConnectOptions(args []string, stderr io.Writer) (connectOptions, error) {
	var opts connectOptions
	flags := flag.NewFlagSet("connect", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&opts.serverURL, "server", "", "Gaoge server HTTPS origin (defaults to saved credentials)")
	flags.StringVar(&opts.pair, "pair", "", "one-time pairing token")
	flags.StringVar(&opts.credentialsFile, "credentials-file", "", "private credentials file (default: <state-dir>/tunnel-credentials.json)")
	flags.StringVar(&opts.workspace, "workspace", ".", "trusted local workspace")
	flags.StringVar(&opts.stateDir, "state-dir", "", "private state outside workspace (default: user config directory/gam)")
	flags.StringVar(&opts.name, "name", "", "optional pairing display name")
	flags.BoolVar(&opts.allowInsecure, "allow-insecure-http", false, "allow an HTTP server for local testing")
	if err := flags.Parse(args); err != nil {
		return opts, err
	}
	if flags.NArg() != 0 {
		return opts, errors.New("unexpected positional arguments")
	}
	if opts.pair != "" && opts.serverURL == "" {
		return opts, errors.New("--server is required with --pair")
	}
	if opts.stateDir == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			return opts, err
		}
		opts.stateDir = filepath.Join(dir, "gam")
	}
	if opts.credentialsFile == "" {
		opts.credentialsFile = filepath.Join(opts.stateDir, "tunnel-credentials.json")
	}
	return opts, nil
}

func runConnect(ctx context.Context, args []string, stdout, stderr io.Writer) (err error) {
	opts, err := parseConnectOptions(args, stderr)
	if err != nil {
		return err
	}
	var localToken [32]byte
	rand.Read(localToken[:])
	token := hex.EncodeToString(localToken[:])
	worker, err := os.Executable()
	if err != nil {
		return err
	}
	// Validate the workspace and private operation state before consuming the
	// one-time pairing token or publishing credentials.
	service, err := server.New(server.Config{Token: token, Workspace: opts.workspace, StateDir: opts.stateDir, WorkerPath: worker})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, service.Close()) }()
	var credentials tunnel.Credentials
	if opts.pair != "" {
		credentials, err = tunnel.Pair(ctx, opts.serverURL, opts.pair, opts.name, opts.allowInsecure)
		if err != nil {
			return err
		}
		if err := tunnel.SaveCredentials(opts.credentialsFile, credentials); err != nil {
			return fmt.Errorf("save tunnel credentials: %w", err)
		}
	} else {
		credentials, err = tunnel.LoadCredentials(opts.credentialsFile)
		if err != nil {
			return fmt.Errorf("load tunnel credentials (use --pair for initial enrollment): %w", err)
		}
		if opts.serverURL != "" && opts.serverURL != credentials.ServerURL && opts.serverURL != credentials.ServerURL+"/" {
			return errors.New("--server differs from saved credentials; pair with the new server explicitly")
		}
	}
	if _, err := fmt.Fprintf(stdout, "GAM tunnel node %s -> %s\n", credentials.NodePublicID, credentials.ServerURL); err != nil {
		return err
	}
	return tunnel.Run(ctx, tunnel.Config{
		Credentials: credentials, Handler: service, LocalServerToken: token, AllowInsecureHTTP: opts.allowInsecure,
		OnDisconnect: func(err error) { _, _ = fmt.Fprintf(stderr, "GAM tunnel disconnected; reconnecting: %v\n", err) },
	})
}
