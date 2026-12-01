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

func readServiceToken(path string) (string, error) {
	if path == "" {
		return "", errors.New("--token-file is required")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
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
	token := strings.TrimSpace(string(data))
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

func runServe(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(stderr)
	listen := flags.String("listen", "127.0.0.1:8787", "loopback HTTP or explicitly configured private mTLS address")
	tlsCert := flags.String("tls-cert", "", "server certificate PEM for private mTLS")
	tlsKey := flags.String("tls-key", "", "server private key PEM")
	clientCA := flags.String("client-ca", "", "trusted client CA PEM; required with TLS")
	tokenFile := flags.String("token-file", "", "private file containing operator bearer token")
	workspace := flags.String("workspace", "", "explicitly trusted local workspace")
	state := flags.String("state-dir", "", "private local operation state outside workspace")
	dockerScope := flags.String("docker-scope", "", "enable Docker with an explicit persistent resource scope")
	dockerHost := flags.String("docker-host", "", "operator-selected Docker Engine address")
	allowBridge := flags.Bool("allow-bridge", false, "allow explicit Docker bridge networking")
	var images, browserOrigins imageFlags
	flags.Var(&images, "image", "allowed preloaded Docker image (repeatable)")
	browserExecutable := flags.String("browser-executable", "", "explicit local Chromium executable (fresh profile)")
	flags.Var(&browserOrigins, "browser-origin", "allowed explicitly requested HTTP(S) navigation origin (repeatable)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	if *workspace == "" && *state != "" {
		return errors.New("--state-dir requires --workspace")
	}
	if *dockerScope == "" && (*dockerHost != "" || len(images) > 0 || *allowBridge) {
		return errors.New("Docker flags require --docker-scope")
	}
	token, err := readServiceToken(*tokenFile)
	if err != nil {
		return err
	}
	tlsConfig, err := loadRemoteTLS(*tlsCert, *tlsKey, *clientCA)
	if err != nil {
		return err
	}
	var ln net.Listener
	if tlsConfig == nil {
		ln, err = listenLoopback(*listen)
	} else {
		ln, err = listenPrivateTLS(*listen)
	}
	if err != nil {
		return err
	}
	defer ln.Close()
	worker, err := os.Executable()
	if err != nil {
		return err
	}
	service, err := server.New(server.Config{
		Token: token, Workspace: *workspace, StateDir: *state, WorkerPath: worker,
		DockerScope: *dockerScope, DockerHost: *dockerHost, AllowedImages: images, AllowBridge: *allowBridge,
		BrowserExecutable: *browserExecutable, BrowserOrigins: browserOrigins,
	})
	if err != nil {
		return err
	}
	defer service.Close()
	httpServer := &http.Server{
		Handler: service, TLSConfig: tlsConfig, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 60 * time.Second,
		IdleTimeout: 90 * time.Second, MaxHeaderBytes: 16 << 10,
	}
	done := make(chan error, 1)
	scheme := "http"
	if tlsConfig != nil {
		scheme = "https"
	}
	go func() {
		if tlsConfig != nil {
			done <- httpServer.ServeTLS(ln, "", "")
		} else {
			done <- httpServer.Serve(ln)
		}
	}()
	fmt.Fprintf(stdout, "%s://%s\n", scheme, ln.Addr().String())
	select {
	case err = <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		service.BeginShutdown()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err = httpServer.Shutdown(shutdown); err != nil {
			_ = httpServer.Close()
			<-done
			return err
		}
		<-done
		return nil
	}
}
