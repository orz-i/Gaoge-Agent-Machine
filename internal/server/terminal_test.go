package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

type stubTerminal struct {
	output    io.Reader
	input     chan []byte
	sizes     chan machine.TerminalSize
	closed    chan struct{}
	once      sync.Once
	writeErr  error
	resizeErr error
	waitErr   error
	result    machine.ProcessResult
	waits     atomic.Int32
}

func newStubTerminal() *stubTerminal {
	return &stubTerminal{input: make(chan []byte, 1), sizes: make(chan machine.TerminalSize, 1), closed: make(chan struct{})}
}

func (t *stubTerminal) Read(data []byte) (int, error) {
	if t.output != nil {
		return t.output.Read(data)
	}
	<-t.closed
	return 0, io.EOF
}

func (t *stubTerminal) Write(data []byte) (int, error) {
	if t.writeErr != nil {
		return 0, t.writeErr
	}
	t.input <- append([]byte(nil), data...)
	return len(data), nil
}

func (t *stubTerminal) Resize(size machine.TerminalSize) error {
	if t.resizeErr != nil {
		return t.resizeErr
	}
	t.sizes <- size
	return nil
}

func (t *stubTerminal) Close() error {
	t.once.Do(func() { close(t.closed) })
	return nil
}

func (t *stubTerminal) Wait(context.Context) (machine.ProcessResult, error) {
	t.waits.Add(1)
	return t.result, t.waitErr
}

type terminalReaderFunc func([]byte) (int, error)

func (f terminalReaderFunc) Read(data []byte) (int, error) { return f(data) }

func testTerminalConnection(t *testing.T, handle func(*websocket.Conn)) (*websocket.Conn, <-chan struct{}) {
	t.Helper()
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		conn, err := terminalUpgrader.Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upgrade fixture connection: %v", err)
			return
		}
		defer closeServerTestResource(t, conn)
		handle(conn)
	}))
	t.Cleanup(srv.Close)
	conn, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if resp != nil {
		defer func() {
			if err := resp.Body.Close(); err != nil {
				t.Errorf("close handshake body: %v", err)
			}
		}()
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeServerTestResource(t, conn)
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("terminal handler did not release its goroutines")
		}
	})
	return conn, done
}

func terminalTestFrame(t *testing.T, conn *websocket.Conn) v1.TerminalMessage {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var msg v1.TerminalMessage
	if err := conn.ReadJSON(&msg); err != nil {
		t.Fatal(err)
	}
	return msg
}

func sendTerminalTestFrame(t *testing.T, conn *websocket.Conn, msg v1.TerminalMessage) {
	t.Helper()
	if err := conn.WriteJSON(msg); err != nil {
		t.Fatal(err)
	}
}

func TestTerminalBridgeInputAndCleanup(t *testing.T) {
	for _, ending := range []string{"close", "unsupported", "disconnect", "cancel", "write failure", "resize failure"} {
		t.Run(ending, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			term := newStubTerminal()
			if ending == "write failure" {
				term.writeErr = io.ErrClosedPipe
			}
			if ending == "resize failure" {
				term.resizeErr = errors.New("resize failed")
			}
			conn, done := testTerminalConnection(t, func(conn *websocket.Conn) {
				closeConn := sync.OnceFunc(func() { closeServerTestResource(t, conn) })
				stop := context.AfterFunc(ctx, closeConn)
				defer stop()
				readMsg := func(msg *v1.TerminalMessage) error { return conn.ReadJSON(msg) }
				writeMsg := func(msg v1.TerminalMessage) error { return conn.WriteJSON(msg) }
				if err := bridgeTerminal(ctx, cancel, readMsg, writeMsg, term, closeConn); err != nil && !errors.Is(err, context.Canceled) && ending != "disconnect" && ending != "write failure" && ending != "resize failure" {
					t.Errorf("terminal bridge: %v", err)
				}
			})
			if term.writeErr == nil && term.resizeErr == nil {
				sendTerminalTestFrame(t, conn, v1.TerminalMessage{Type: "input"})
				sendTerminalTestFrame(t, conn, v1.TerminalMessage{Type: "input", Data: []byte("hello")})
				select {
				case data := <-term.input:
					if string(data) != "hello" {
						t.Fatalf("input changed: %q", data)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("terminal did not consume input")
				}
				sendTerminalTestFrame(t, conn, v1.TerminalMessage{Type: "resize", Rows: 31, Cols: 91})
				select {
				case size := <-term.sizes:
					if size.Rows != 31 || size.Cols != 91 {
						t.Fatalf("size changed: %+v", size)
					}
				case <-time.After(2 * time.Second):
					t.Fatal("terminal did not consume resize")
				}
			}
			switch ending {
			case "disconnect":
				closeServerTestResource(t, conn)
			case "cancel":
				cancel()
			case "write failure":
				sendTerminalTestFrame(t, conn, v1.TerminalMessage{Type: "input", Data: []byte("fail")})
			case "resize failure":
				sendTerminalTestFrame(t, conn, v1.TerminalMessage{Type: "resize", Rows: 1, Cols: 1})
			default:
				sendTerminalTestFrame(t, conn, v1.TerminalMessage{Type: ending})
			}
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("terminal did not stop after input ended")
			}
			select {
			case <-term.closed:
			default:
				t.Fatal("terminal process was not closed")
			}
			if term.waits.Load() != 0 {
				t.Fatal("sent exit after terminal cancellation")
			}
		})
	}
}

func TestTerminalOutputAndErrorFrames(t *testing.T) {
	for _, ending := range []string{"exit", "read error", "wait error"} {
		t.Run(ending, func(t *testing.T) {
			term := newStubTerminal()
			term.output = strings.NewReader("tail")
			term.result = machine.ProcessResult{ExitCode: 7}
			if ending == "read error" {
				term.output = terminalReaderFunc(func(data []byte) (int, error) { return copy(data, "tail"), io.ErrUnexpectedEOF })
			}
			if ending == "wait error" {
				term.waitErr = errors.New("wait failed")
			}
			conn, done := testTerminalConnection(t, func(conn *websocket.Conn) {
				writeMsg := func(msg v1.TerminalMessage) error { return conn.WriteJSON(msg) }
				err := writeTerminalOutput(context.Background(), writeMsg, term)
				if ending == "exit" && err != nil {
					t.Errorf("terminal output: %v", err)
				}
			})
			output := terminalTestFrame(t, conn)
			if output.Type != "output" || string(output.Data) != "tail" {
				t.Fatalf("lost final output: %+v", output)
			}
			last := terminalTestFrame(t, conn)
			switch ending {
			case "exit":
				if last.Type != "exit" || last.Result == nil || last.Result.ExitCode != 7 {
					t.Fatalf("exit frame changed: %+v", last)
				}
			case "read error":
				if last.Type != "error" || last.Error == nil || last.Error.Code != "terminal_read_failed" {
					t.Fatalf("read error frame changed: %+v", last)
				}
			case "wait error":
				if last.Type != "error" || last.Error == nil || last.Error.Code != "terminal_wait_failed" {
					t.Fatalf("wait error frame changed: %+v", last)
				}
			}
			<-done
			if ending == "read error" && term.waits.Load() != 0 {
				t.Fatal("waited after terminal read failure")
			}
		})
	}
}

func TestTerminalStartValidationAndFailure(t *testing.T) {
	s := newLocalTestServer(t)
	for _, tc := range []struct {
		name string
		msg  v1.TerminalMessage
		code string
	}{
		{name: "missing start", msg: v1.TerminalMessage{Type: "input"}, code: "invalid_start"},
		{name: "zero size", msg: v1.TerminalMessage{Type: "start", Command: &machine.Command{Args: []string{"missing"}}}, code: "invalid_start"},
		{name: "start failure", msg: v1.TerminalMessage{Type: "start", Command: &machine.Command{Args: []string{"gam-nonexistent-test-program"}}, Rows: 24, Cols: 80}, code: "terminal_start_failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, _ := testTerminalConnection(t, func(conn *websocket.Conn) { s.serveTerminal(s.ctx, s.localInfo(), conn) })
			sendTerminalTestFrame(t, conn, tc.msg)
			msg := terminalTestFrame(t, conn)
			if msg.Type != "error" || msg.Error == nil || msg.Error.Code != tc.code {
				t.Fatalf("unexpected start error: %+v", msg)
			}
		})
	}
}

func TestTerminalShutdownBeforeStart(t *testing.T) {
	s := newLocalTestServer(t)
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	conn, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/v1/machines/local/terminal", http.Header{"Authorization": {"Bearer " + strings.Repeat("t", 32)}})
	if resp != nil {
		defer func() {
			if err := resp.Body.Close(); err != nil {
				t.Errorf("close handshake body: %v", err)
			}
		}()
	}
	if err != nil {
		t.Fatal(err)
	}
	defer closeServerTestResource(t, conn)
	done := make(chan error, 1)
	go func() { done <- s.Close() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown waited for terminal start timeout")
	}
	if err := conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	var msg v1.TerminalMessage
	if err := conn.ReadJSON(&msg); err == nil {
		t.Fatalf("terminal remained open after shutdown: %+v", msg)
	}
}
