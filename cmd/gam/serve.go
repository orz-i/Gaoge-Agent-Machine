package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/orz-i/Gaoge-Agent-Machine/internal/platform"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/server"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

func readServiceToken(path string) (token string, err error) {
	if path == "" {
		return "", errors.New("--token-file is required")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close token file: %w", closeErr))
		}
	}()
	if err = platform.CheckPrivateFile(f); errors.Is(err, platform.ErrNotPrivate) {
		return "", errors.New("token file must be a private regular file (" + platform.NotPrivateReason(err, "0600") + ")")
	} else if err != nil {
		return "", err
	}
	data, err := io.ReadAll(io.LimitReader(f, 1025))
	if err != nil {
		return "", err
	}
	if len(data) > 1024 {
		return "", errors.New("token file too large")
	}
	token = strings.TrimSpace(string(data))
	if len(token) < 32 || strings.ContainsAny(token, " \t\r\n") {
		return "", errors.New("token must contain at least 32 non-whitespace characters")
	}
	return token, nil
}

// The initial service is intentionally loopback-only. A trusted external
// access layer may forward the connection; GAM does not expose a public daemon.
func listenLoopback(addr string) (net.Listener, error) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return nil, errors.New("--listen requires a literal loopback address")
	}
	return net.Listen("tcp", addr)
}

type serveOptions struct {
	listen        string
	tlsCert       string
	tlsKey        string
	clientCA      string
	tokenFile     string
	detachConsole bool
	config        server.Config
}

func parseServeOptions(args []string, stderr io.Writer) (serveOptions, error) {
	var opts serveOptions
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&opts.listen, "listen", "127.0.0.1:8787", "loopback HTTP or explicitly configured private mTLS address")
	flags.StringVar(&opts.tlsCert, "tls-cert", "", "server certificate PEM for private mTLS")
	flags.StringVar(&opts.tlsKey, "tls-key", "", "server private key PEM")
	flags.StringVar(&opts.clientCA, "client-ca", "", "trusted client CA PEM; required with TLS")
	flags.StringVar(&opts.tokenFile, "token-file", "", "private file containing operator bearer token")
	flags.BoolVar(&opts.detachConsole, "detach-console", false, "detach a dedicated Windows console window at startup (no-op on other platforms)")
	var cfg serviceConfig
	cfg.bindFlags(flags)
	flags.Int64Var(&cfg.maxUploadBytes, "max-upload-bytes", machine.MaxUploadBytes, "file upload limit in bytes (0: 256 MiB default; maximum: 512 MiB)")
	flags.BoolVar(&cfg.allowBridge, "allow-bridge", false, "allow explicit container bridge networking")
	if err := cfg.parse(flags, args); err != nil {
		return opts, err
	}
	if cfg.maxUploadBytes < 0 || cfg.maxUploadBytes > machine.MaxUploadCeilingBytes {
		return opts, fmt.Errorf("--max-upload-bytes must be between 1 and %d (0 uses the default)", machine.MaxUploadCeilingBytes)
	}
	if cfg.workspace == "" && cfg.stateDir != "" {
		return opts, errors.New("--state-dir requires --workspace")
	}
	hasWSLCFlags := cfg.ContainerRuntime == "wslc" || cfg.hasWSLCOptions()
	if cfg.DockerScope == "" && (cfg.DockerHost != "" || len(cfg.AllowedImages) > 0 || cfg.allowBridge || hasWSLCFlags) {
		return opts, errors.New("docker flags require --docker-scope")
	}
	if cfg.ContainerRuntime == "docker" && !hasWSLCFlags {
		cfg.ContainerRuntime = ""
	}
	var err error
	opts.config, err = cfg.serverConfig()
	return opts, err
}

func runServe(ctx context.Context, args []string, stdout, stderr io.Writer) (err error) {
	opts, err := parseServeOptions(args, stderr)
	if err != nil {
		return err
	}
	if opts.detachConsole {
		detachOwnConsole(&stdout, &stderr)
	}
	opts.config.Token, err = readServiceToken(opts.tokenFile)
	if err != nil {
		return err
	}
	tlsConfig, err := loadRemoteTLS(opts.tlsCert, opts.tlsKey, opts.clientCA)
	if err != nil {
		return err
	}
	var ln net.Listener
	if tlsConfig == nil {
		ln, err = listenLoopback(opts.listen)
	} else {
		ln, err = listenPrivateTLS(opts.listen)
	}
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := ln.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
			err = errors.Join(err, fmt.Errorf("close service listener: %w", closeErr))
		}
	}()
	opts.config.WorkerPath, err = os.Executable()
	if err != nil {
		return err
	}
	service, err := server.New(opts.config)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := service.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close service: %w", closeErr))
		}
	}()
	httpServer := serviceHTTPServer(service)
	httpServer.TLSConfig = tlsConfig
	return serveHTTP(ctx, httpServer, service, ln, stdout)
}

func serveHTTP(ctx context.Context, httpServer *http.Server, service *server.Server, ln net.Listener, stdout io.Writer) (err error) {
	defer func() {
		if closeErr := httpServer.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close HTTP server: %w", closeErr))
		}
	}()
	done := make(chan error, 1)
	scheme := "http"
	if httpServer.TLSConfig != nil {
		scheme = "https"
	}
	go func() {
		if httpServer.TLSConfig != nil {
			done <- httpServer.ServeTLS(ln, "", "")
		} else {
			done <- httpServer.Serve(ln)
		}
	}()
	if _, err := fmt.Fprintf(stdout, "%s://%s\n", scheme, ln.Addr().String()); err != nil {
		return errors.Join(err, shutdownHTTP(httpServer, service, done))
	}
	select {
	case err = <-done:
		return httpServeError(err)
	case <-ctx.Done():
		return shutdownHTTP(httpServer, service, done)
	}
}

func shutdownHTTP(httpServer *http.Server, service *server.Server, done <-chan error) error {
	service.BeginShutdown()
	shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := httpServer.Shutdown(shutdown)
	if err != nil {
		err = errors.Join(err, httpServer.Close())
	}
	return errors.Join(err, httpServeError(<-done))
}

func httpServeError(err error) error {
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
