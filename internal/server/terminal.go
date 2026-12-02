package server

import (
	"context"
	"errors"
	"io"
	"net/http"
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
	defer conn.Close()
	conn.SetReadLimit(128 << 10)
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	// Shutdown must also close a connection still waiting for its start frame.
	stopConn := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopConn()
	send := func(msg v1.TerminalMessage) bool {
		_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		return conn.WriteJSON(msg) == nil
	}
	var start v1.TerminalMessage
	if err = conn.ReadJSON(&start); err != nil {
		return
	}
	if start.Type != "start" || start.Command == nil || len(start.Command.Args) == 0 || start.Rows == 0 || start.Cols == 0 {
		send(v1.TerminalMessage{Type: "error", Error: &v1.Error{Code: "invalid_start", Message: "start frame requires command and nonzero terminal size"}})
		return
	}
	size := machine.TerminalSize{Rows: start.Rows, Cols: start.Cols}
	var term interface {
		io.ReadWriteCloser
		Resize(machine.TerminalSize) error
		Wait(context.Context) (machine.ProcessResult, error)
	}
	if m.Backend == "local" {
		term, err = s.local.StartTerminal(ctx, *start.Command, size)
	} else {
		term, err = s.docker.StartTerminal(ctx, m.ID, *start.Command, size)
	}
	if err != nil {
		send(v1.TerminalMessage{Type: "error", Error: &v1.Error{Code: "terminal_start_failed", Message: err.Error()}})
		return
	}
	defer term.Close()
	stopTerm := context.AfterFunc(ctx, func() { _ = term.Close() })
	defer stopTerm()
	_ = conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(60 * time.Second)) })
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		defer cancel()
		for {
			var msg v1.TerminalMessage
			if conn.ReadJSON(&msg) != nil {
				return
			}
			_ = conn.SetReadDeadline(time.Now().Add(60 * time.Second))
			switch msg.Type {
			case "input":
				if len(msg.Data) > 0 {
					if _, err := term.Write(msg.Data); err != nil {
						return
					}
				}
			case "resize":
				if term.Resize(machine.TerminalSize{Rows: msg.Rows, Cols: msg.Cols}) != nil {
					return
				}
			case "close":
				return
			default:
				return
			}
		}
	}()
	pingDone := make(chan struct{})
	go func() {
		defer close(pingDone)
		tick := time.NewTicker(20 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)) != nil {
					cancel()
					return
				}
			}
		}
	}()
	defer func() {
		cancel()
		_ = conn.Close()
		_ = term.Close()
		<-readerDone
		<-pingDone
	}()
	buf := make([]byte, 16<<10)
	for {
		n, readErr := term.Read(buf)
		if n > 0 && !send(v1.TerminalMessage{Type: "output", Data: buf[:n]}) {
			return
		}
		if readErr != nil {
			if !errors.Is(readErr, io.EOF) && ctx.Err() == nil {
				send(v1.TerminalMessage{Type: "error", Error: &v1.Error{Code: "terminal_read_failed", Message: readErr.Error()}})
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
		send(v1.TerminalMessage{Type: "error", Error: &v1.Error{Code: "terminal_wait_failed", Message: err.Error()}})
		return
	}
	send(v1.TerminalMessage{Type: "exit", Result: &result})
}
