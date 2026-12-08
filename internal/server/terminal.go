package server

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

var terminalUpgrader = websocket.Upgrader{
	HandshakeTimeout: 5 * time.Second,
	// Go's authenticated SDK is the initial consumer. Browser origins are
	// not permitted to open this local control connection.
	CheckOrigin: func(r *http.Request) bool { return r.Header.Get("Origin") == "" },
}

type terminalProcess interface {
	io.ReadWriteCloser
	Resize(machine.TerminalSize) error
	Wait(context.Context) (machine.ProcessResult, error)
}

var errTerminalShutdown = errors.New("service is shutting down")

// withTerminal shares admission, target policy and shutdown tracking between
// direct WebSockets and in-process duplex transports.
func (s *Server) withTerminal(parent context.Context, routeID string, serve func(context.Context, v1.Machine) error) error {
	if !s.beginTerminal() {
		return errTerminalShutdown
	}
	defer s.terminals.Done()
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(s.ctx, cancel)
	defer func() { stop(); cancel() }()
	// target is also the policy lookup used by getTarget for HTTP requests.
	m, err := s.target(ctx, routeID)
	if err != nil {
		return err
	}
	if !m.Terminal {
		return errDisabled
	}
	return serve(ctx, m)
}

func (s *Server) terminal(w http.ResponseWriter, r *http.Request) {
	err := s.withTerminal(r.Context(), r.PathValue("machine"), func(ctx context.Context, m v1.Machine) error {
		conn, err := terminalUpgrader.Upgrade(w, r, nil)
		if err == nil {
			s.serveTerminal(ctx, m, conn)
		}
		// Upgrade owns its HTTP error response; an upgraded session owns its frames.
		return nil
	})
	if errors.Is(err, errTerminalShutdown) {
		fail(w, http.StatusServiceUnavailable, "shutdown", err, nil)
	} else if err != nil {
		respondError(w, err, nil)
	}
}

func (s *Server) serveTerminal(parent context.Context, m v1.Machine, conn *websocket.Conn) {
	closeConn := sync.OnceFunc(func() { closeTerminalResource(conn, "connection") })
	defer closeConn()
	conn.SetReadLimit(128 << 10)
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return
	}
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	// Shutdown must also close a connection still waiting for its start frame.
	stopConn := context.AfterFunc(ctx, closeConn)
	defer stopConn()
	readMsg := func(msg *v1.TerminalMessage) error {
		if err := conn.ReadJSON(msg); err != nil {
			return err
		}
		return conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	}
	writeMsg := func(msg v1.TerminalMessage) error {
		if err := conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
			return err
		}
		return conn.WriteJSON(msg)
	}
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(60 * time.Second)) })
	pingDone := make(chan struct{})
	go func() {
		defer close(pingDone)
		pingTerminal(ctx, cancel, conn)
	}()
	defer func() { cancel(); closeConn(); <-pingDone }()
	s.serveTerminalMessages(ctx, m, readMsg, writeMsg, closeConn) //nolint:errcheck // Session failures are sent as terminal error frames; the socket is closed on return.
}

// ServeTerminalDuplex runs a connection-scoped terminal without an HTTP upgrade.
// The caller must unblock readMsg on ctx cancellation and when this method
// returns (usually by closing its transport). Callbacks must not retain messages.
func (s *Server) ServeTerminalDuplex(ctx context.Context, routeID string, readMsg func(*v1.TerminalMessage) error, writeMsg func(v1.TerminalMessage) error) error {
	return s.withTerminal(ctx, routeID, func(ctx context.Context, m v1.Machine) error {
		return s.serveTerminalMessages(ctx, m, readMsg, writeMsg, nil)
	})
}

func defaultTerminalCommand(backend string) machine.Command {
	shell := "/bin/sh"
	if backend == "local" {
		if runtime.GOOS == "windows" {
			shell = "cmd.exe"
			if powershell, err := exec.LookPath("powershell.exe"); err == nil {
				shell = powershell
			}
		} else if preferred := os.Getenv("SHELL"); preferred != "" {
			shell = preferred
		}
	}
	return machine.Command{Args: []string{shell}, Dir: "."}
}

// DefaultShellForBackend reports the default terminal shell, using only the
// executable name on Windows and the shell path on POSIX backends.
func DefaultShellForBackend(backend string) string {
	shell := defaultTerminalCommand(backend).Args[0]
	if backend == "local" && runtime.GOOS == "windows" {
		return filepath.Base(shell)
	}
	return shell
}

func (s *Server) serveTerminalMessages(parent context.Context, m v1.Machine, readMsg func(*v1.TerminalMessage) error, writeMsg func(v1.TerminalMessage) error, closeRead func()) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	start, err := readTerminalStart(ctx, readMsg)
	if err != nil {
		return err
	}
	if start.Type != "start" || start.Rows == 0 || start.Cols == 0 {
		return terminalError(writeMsg, "invalid_start", "start frame requires nonzero terminal size")
	}
	command := defaultTerminalCommand(m.Backend)
	if start.Command != nil && len(start.Command.Args) > 0 {
		command = *start.Command
	}
	size := machine.TerminalSize{Rows: start.Rows, Cols: start.Cols}
	term, err := s.startTerminal(ctx, m, command, size)
	if err != nil {
		return terminalError(writeMsg, "terminal_start_failed", "terminal could not be started")
	}
	return bridgeTerminal(ctx, cancel, readMsg, writeMsg, term, closeRead)
}

func readTerminalStart(ctx context.Context, readMsg func(*v1.TerminalMessage) error) (v1.TerminalMessage, error) {
	type startResult struct {
		msg v1.TerminalMessage
		err error
	}
	result := make(chan startResult, 1)
	go func() {
		var msg v1.TerminalMessage
		err := readMsg(&msg)
		result <- startResult{msg: msg, err: err}
	}()
	select {
	case <-ctx.Done():
		return v1.TerminalMessage{}, ctx.Err()
	case start := <-result:
		return start.msg, start.err
	}
}

func (s *Server) startTerminal(ctx context.Context, m v1.Machine, command machine.Command, size machine.TerminalSize) (terminalProcess, error) {
	if m.Backend == "local" {
		return s.local.StartTerminal(ctx, command, size)
	}
	return s.docker.StartTerminal(ctx, m.ID, command, size)
}

func closeTerminalResource(resource io.Closer, name string) {
	if err := resource.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		log.Printf("GAM: close terminal %s: %v", name, err)
	}
}

func terminalError(writeMsg func(v1.TerminalMessage) error, code, message string) error {
	err := errors.New(message)
	return errors.Join(err, writeMsg(v1.TerminalMessage{Type: "error", Error: &v1.Error{Code: code, Message: message}}))
}

func bridgeTerminal(ctx context.Context, cancel context.CancelFunc, readMsg func(*v1.TerminalMessage) error, writeMsg func(v1.TerminalMessage) error, term terminalProcess, closeRead func()) error {
	closeTerm := sync.OnceFunc(func() { closeTerminalResource(term, "process") })
	defer closeTerm()
	stopTerm := context.AfterFunc(ctx, closeTerm)
	defer stopTerm()
	readerDone := make(chan struct{})
	inputResult := make(chan error, 1)
	go func() {
		defer close(readerDone)
		defer cancel()
		inputResult <- readTerminalInput(ctx, readMsg, term)
	}()
	defer func() {
		cancel()
		closeTerm()
		if closeRead != nil {
			closeRead()
			<-readerDone
		}
	}()
	err := writeTerminalOutput(ctx, writeMsg, term)
	select {
	case inputErr := <-inputResult:
		if inputErr != nil {
			return inputErr
		}
		return err
	default:
		return err
	}
}

func readTerminalInput(ctx context.Context, readMsg func(*v1.TerminalMessage) error, term terminalProcess) error {
	for {
		var msg v1.TerminalMessage
		if err := readMsg(&msg); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		switch msg.Type {
		case "input":
			if len(msg.Data) > 0 {
				if _, err := term.Write(msg.Data); err != nil {
					return err
				}
			}
		case "resize":
			if err := term.Resize(machine.TerminalSize{Rows: msg.Rows, Cols: msg.Cols}); err != nil {
				return err
			}
		default:
			// Both "close" and unsupported frames end this connection's PTY.
			return nil
		}
	}
}

func pingTerminal(ctx context.Context, cancel context.CancelFunc, conn *websocket.Conn) {
	tick := time.NewTicker(20 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)); err != nil {
				cancel()
				return
			}
		}
	}
}

func writeTerminalOutput(ctx context.Context, writeMsg func(v1.TerminalMessage) error, term terminalProcess) error {
	buf := make([]byte, 16<<10)
	for {
		n, readErr := term.Read(buf)
		if n > 0 {
			if err := writeMsg(v1.TerminalMessage{Type: "output", Data: buf[:n]}); err != nil {
				return err
			}
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) && ctx.Err() == nil {
				return terminalError(writeMsg, "terminal_read_failed", "terminal output could not be read")
			}
			break
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	result, err := term.Wait(ctx)
	if err != nil {
		return terminalError(writeMsg, "terminal_wait_failed", "terminal exit could not be observed")
	}
	return writeMsg(v1.TerminalMessage{Type: "exit", Result: &result})
}
