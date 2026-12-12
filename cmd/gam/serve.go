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

type imageFlags []string

func (f *imageFlags) String() string { return strings.Join(*f, ",") }
func (f *imageFlags) Set(s string) error {
	if strings.TrimSpace(s) == "" {
		return errors.New("empty image")
	}
	*f = append(*f, s)
	return nil
}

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
	disableBrowser bool
	listen         string
	tlsCert        string
	tlsKey         string
	clientCA       string
	tokenFile      string
	config         server.Config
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
	flags.StringVar(&opts.config.Workspace, "workspace", "", "explicitly trusted local workspace")
	flags.StringVar(&opts.config.StateDir, "state-dir", "", "private local operation state outside workspace")
	flags.Int64Var(&opts.config.MaxUploadBytes, "max-upload-bytes", machine.MaxUploadBytes, "file upload limit in bytes (0: 256 MiB default; maximum: 512 MiB)")
	flags.StringVar(&opts.config.ContainerRuntime, "container-runtime", "docker", "container backend: docker (default) or wslc (Windows WSL Containers)")
	flags.StringVar(&opts.config.DockerScope, "docker-scope", "", "enable container backend with an explicit persistent resource scope")
	flags.StringVar(&opts.config.DockerHost, "docker-host", "", "operator-selected Docker Engine address")
	flags.StringVar(&opts.config.WSLCOptions.Session, "wslc-session", "", "optional WSLC session name (--container-runtime=wslc)")
	flags.Int64Var(&opts.config.WSLCOptions.WorkspaceVHDBytes, "wslc-workspace-vhd-bytes", 0, "optional hard disk quota in bytes for WSLC VHD workspaces (0: guest driver)")
	flags.BoolVar(&opts.config.WSLCOptions.AllowUnboundedPids, "wslc-allow-unbounded-pids", false, "explicitly accept that WSLC root workloads have no enforced process limit")
	flags.BoolVar(&opts.config.AllowBridge, "allow-bridge", false, "allow explicit container bridge networking")
	var images, browserOrigins imageFlags
	flags.Var(&images, "image", "allowed preloaded container image (repeatable)")
	flags.StringVar(&opts.config.BrowserExecutable, "browser-executable", "", "explicit local Chromium executable (fresh profile)")
	flags.BoolVar(&opts.disableBrowser, "disable-browser", false, "disable browser discovery and browser sessions")
	flags.BoolVar(&opts.config.AllowHostDesktop, "allow-host-desktop", false, "allow preview and control of the interactive Windows host desktop")
	flags.Var(&browserOrigins, "browser-origin", "allowed explicitly requested HTTP(S) navigation origin (repeatable)")
	if err := flags.Parse(args); err != nil {
		return opts, err
	}
	if flags.NArg() != 0 {
		return opts, errors.New("unexpected positional arguments")
	}
	var explicitBrowserFlag bool
	flags.Visit(func(f *flag.Flag) {
		if f.Name == "browser-executable" || f.Name == "browser-origin" {
			explicitBrowserFlag = true
		}
	})
	if opts.disableBrowser && explicitBrowserFlag {
		return opts, errors.New("--disable-browser cannot be combined with --browser-executable or --browser-origin")
	}
	return validateServeOptions(opts, images, browserOrigins)
}

func validateServeOptions(opts serveOptions, images, browserOrigins imageFlags) (serveOptions, error) {
	if opts.config.MaxUploadBytes < 0 || opts.config.MaxUploadBytes > machine.MaxUploadCeilingBytes {
		return opts, fmt.Errorf("--max-upload-bytes must be between 1 and %d (0 uses the default)", machine.MaxUploadCeilingBytes)
	}
	if opts.config.Workspace == "" && opts.config.StateDir != "" {
		return opts, errors.New("--state-dir requires --workspace")
	}
	hasWSLCFlags := serveHasWSLCFlags(opts.config)
	if opts.config.DockerScope == "" && (opts.config.DockerHost != "" || len(images) > 0 || opts.config.AllowBridge || hasWSLCFlags) {
		return opts, errors.New("docker flags require --docker-scope")
	}
	if opts.config.ContainerRuntime == "docker" && !hasWSLCFlags {
		opts.config.ContainerRuntime = ""
	}
	opts.config.AllowedImages = images
	opts.config.BrowserOrigins = browserOrigins
	if err := configureBrowser(&opts.config, opts.disableBrowser); err != nil {
		return opts, err
	}
	return opts, nil
}

func serveHasWSLCFlags(config server.Config) bool {
	return config.ContainerRuntime == "wslc" || config.WSLCOptions.Session != "" || config.WSLCOptions.WorkspaceVHDBytes != 0 || config.WSLCOptions.AllowUnboundedPids
}

func configureBrowser(config *server.Config, disabled bool) error {
	if disabled {
		if config.BrowserExecutable != "" || len(config.BrowserOrigins) > 0 {
			return errors.New("--disable-browser cannot be combined with --browser-executable or --browser-origin")
		}
		config.BrowserExecutable = ""
		return nil
	}
	if config.Workspace != "" && config.BrowserExecutable == "" {
		config.BrowserExecutable = machine.DiscoverBrowserExecutable()
	}
	if config.BrowserExecutable == "" && len(config.BrowserOrigins) > 0 {
		return errors.New("--browser-origin requires an installed browser; discovery found none (set --browser-executable)")
	}
	return nil
}

func runServe(ctx context.Context, args []string, stdout, stderr io.Writer) (err error) {
	opts, err := parseServeOptions(args, stderr)
	if err != nil {
		return err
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
	httpServer := &http.Server{
		Handler: service, TLSConfig: tlsConfig, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 60 * time.Second,
		IdleTimeout: 90 * time.Second, MaxHeaderBytes: 16 << 10,
	}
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
