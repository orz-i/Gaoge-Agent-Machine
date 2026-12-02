package server

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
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

func (s *Server) terminal(w http.ResponseWriter, r *http.Request) {
	if !s.beginTerminal() {
		fail(w, 503, "shutdown", errors.New("service is shutting down"), nil)
		return
	}
	defer s.terminals.Done()
	m, ok := s.getTarget(w, r)
	if !ok {
		return
	}
	if !m.Terminal {
		respondError(w, errDisabled, nil)
		return
	}
	conn, err := terminalUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	s.serveTerminal(r.Context(), m, conn)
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
	var start v1.TerminalMessage
	if err := conn.ReadJSON(&start); err != nil {
		return
	}
	if start.Type != "start" || start.Command == nil || len(start.Command.Args) == 0 || start.Rows == 0 || start.Cols == 0 {
		sendTerminalMessage(conn, v1.TerminalMessage{Type: "error", Error: &v1.Error{Code: "invalid_start", Message: "start frame requires command and nonzero terminal size"}})
		return
	}
	size := machine.TerminalSize{Rows: start.Rows, Cols: start.Cols}
	term, err := s.startTerminal(ctx, m, *start.Command, size)
	if err != nil {
		sendTerminalMessage(conn, v1.TerminalMessage{Type: "error", Error: &v1.Error{Code: "terminal_start_failed", Message: err.Error()}})
		return
	}
	bridgeTerminal(ctx, cancel, conn, term, closeConn)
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

func sendTerminalMessage(conn *websocket.Conn, msg v1.TerminalMessage) bool {
	if err := conn.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return false
	}
	return conn.WriteJSON(msg) == nil
}

func bridgeTerminal(ctx context.Context, cancel context.CancelFunc, conn *websocket.Conn, term terminalProcess, closeConn func()) {
	closeTerm := sync.OnceFunc(func() { closeTerminalResource(term, "process") })
	defer closeTerm()
	stopTerm := context.AfterFunc(ctx, closeTerm)
	defer stopTerm()
	if err := conn.SetReadDeadline(time.Now().Add(60 * time.Second)); err != nil {
		return
	}
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(60 * time.Second)) })
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		defer cancel()
		readTerminalInput(conn, term)
	}()
	pingDone := make(chan struct{})
	go func() {
		defer close(pingDone)
		pingTerminal(ctx, cancel, conn)
	}()
	defer func() {
		cancel()
		closeConn()
		closeTerm()
		<-readerDone
		<-pingDone
	}()
	writeTerminalOutput(ctx, conn, term)
}

func readTerminalInput(conn *websocket.Conn, term terminalProcess) {
	for {
		var msg v1.TerminalMessage
		if err := conn.ReadJSON(&msg); err != nil {
			return
		}
		if err := conn.SetReadDeadline(time.Now().Add(60 * time.Second)); err != nil {
			return
		}
		switch msg.Type {
		case "input":
			if len(msg.Data) > 0 {
				if _, err := term.Write(msg.Data); err != nil {
					return
				}
			}
		case "resize":
			if err := term.Resize(machine.TerminalSize{Rows: msg.Rows, Cols: msg.Cols}); err != nil {
				return
			}
		default:
			// Both "close" and unsupported frames end this connection's PTY.
			return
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

func writeTerminalOutput(ctx context.Context, conn *websocket.Conn, term terminalProcess) {
	buf := make([]byte, 16<<10)
	for {
		n, readErr := term.Read(buf)
		if n > 0 && !sendTerminalMessage(conn, v1.TerminalMessage{Type: "output", Data: buf[:n]}) {
			return
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) && ctx.Err() == nil {
				sendTerminalMessage(conn, v1.TerminalMessage{Type: "error", Error: &v1.Error{Code: "terminal_read_failed", Message: readErr.Error()}})
				return
			}
			break
		}
	}
	if ctx.Err() != nil {
		return
	}
	result, err := term.Wait(ctx)
	if err != nil {
		sendTerminalMessage(conn, v1.TerminalMessage{Type: "error", Error: &v1.Error{Code: "terminal_wait_failed", Message: err.Error()}})
		return
	}
	sendTerminalMessage(conn, v1.TerminalMessage{Type: "exit", Result: &result})
}
