package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/connectstate"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/server"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/tunnel"
)

// Both transports use the same authenticated server and backend handles. The
// daemon installer never enters this loop; only the service process listens.
func runConnectListeners(ctx context.Context, opts connectOptions, service *server.Server, localRuntime *connectstate.Runtime, credentials tunnel.Credentials, token string, stdout, stderr io.Writer) (err error) {
	ln, err := listenLoopback(opts.localListen)
	if err != nil {
		return fmt.Errorf("listen for local management: %w", err)
	}
	defer func() {
		if closeErr := ln.Close(); !errors.Is(closeErr, net.ErrClosed) {
			err = errors.Join(err, closeErr)
		}
	}()
	if err := localRuntime.SetLocalAPI(ln.Addr().String()); err != nil {
		return err
	}
	if err := writeConnectListening(stdout, opts, credentials, ln.Addr()); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	httpServer := &http.Server{
		Handler: localConnectHandler(service, localRuntime, token, cancel), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 60 * time.Second,
		IdleTimeout: 90 * time.Second, MaxHeaderBytes: 16 << 10,
	}
	httpDone := make(chan error, 1)
	var tunnelDone chan error
	stateErrors := make(chan error, 1)
	var firstStateError sync.Once
	go func() { httpDone <- httpServer.Serve(ln) }()
	if !opts.localOnly {
		tunnelDone = make(chan error, 1)
		go func() {
			tunnelDone <- tunnel.Run(ctx, tunnel.Config{
				Credentials: credentials, Handler: service, LocalServerToken: token, AllowInsecureHTTP: opts.allowInsecure,
				OnStateChange: func(state v1.TunnelState) {
					if err := localRuntime.SetTunnelState(state); err != nil {
						firstStateError.Do(func() { stateErrors <- fmt.Errorf("persist tunnel state: %w", err) })
						cancel()
					}
				},
				OnDisconnect: func(error) {
					// Peer-controlled error strings can contain credentials. Keep the
					// diagnostic public and the detailed error within the transport.
					fmt.Fprintln(stderr, "GAM tunnel disconnected; reconnecting") //nolint:errcheck // Best-effort public disconnect notice.
				},
			})
		}()
	}
	return waitConnectListeners(ctx, cancel, httpServer, service, httpDone, tunnelDone, stateErrors)
}

func writeConnectListening(stdout io.Writer, opts connectOptions, credentials tunnel.Credentials, address net.Addr) error {
	if opts.localOnly {
		_, err := fmt.Fprintf(stdout, "GAM local-only workbench (tunnel stopped)\nlocal API: http://%s\n", address)
		return err
	}
	_, err := fmt.Fprintf(stdout, "GAM tunnel node %s -> %s\nlocal API: http://%s\n", credentials.NodePublicID, credentials.ServerURL, address)
	return err
}

// Shutdown control is restricted to the loopback listener. Core API requests
// and tunnel requests still use the same Server and operation worker handles.
func localConnectHandler(service *server.Server, localRuntime *connectstate.Runtime, token string, shutdown context.CancelFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/management/shutdown" {
			service.ServeHTTP(w, r)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 || r.Header.Get("Origin") != "" {
			http.Error(w, "valid local bearer token required", http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		status := localRuntime.Snapshot()
		if r.Header.Get("X-GAM-Instance-ID") != status.InstanceID || r.Header.Get("X-GAM-PID") != strconv.Itoa(status.PID) || r.Header.Get("X-GAM-Started-At") != status.StartedAt.Format(time.RFC3339Nano) || !status.ProcessRunning {
			http.Error(w, "shutdown belongs to a different runtime; reload metadata", http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusAccepted)
		shutdown()
	})
}

func waitConnectListeners(ctx context.Context, cancel context.CancelFunc, httpServer *http.Server, service *server.Server, httpDone, tunnelDone <-chan error, stateErrors <-chan error) error {
	var err error
	select {
	case err = <-httpDone:
		err = httpServeError(err)
		httpDone = nil
	case err = <-tunnelDone:
		tunnelDone = nil
	case <-ctx.Done():
	}
	cancel()
	service.BeginShutdown()
	shutdown, stop := context.WithTimeout(context.Background(), 10*time.Second)
	defer stop()
	if shutdownErr := httpServer.Shutdown(shutdown); shutdownErr != nil {
		err = errors.Join(err, shutdownErr)
	}
	err = errors.Join(err, httpServer.Close())
	if httpDone != nil {
		err = errors.Join(err, httpServeError(<-httpDone))
	}
	if tunnelDone != nil {
		err = errors.Join(err, <-tunnelDone)
	}
	select {
	case stateErr := <-stateErrors:
		err = errors.Join(err, stateErr)
	default:
	}
	return err
}
