package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	v1 "github.com/orz-i/Gaoge-Agent-Machine/api/v1"
	"github.com/orz-i/Gaoge-Agent-Machine/internal/tunnel"
	"github.com/orz-i/Gaoge-Agent-Machine/machine"
)

type memoryTerminalMessage struct {
	kind int
	data []byte
}

type memoryTerminalConn struct {
	ctx    context.Context
	cancel context.CancelFunc
	ready  chan struct{}
	once   sync.Once
	input  chan memoryTerminalMessage
	output chan v1.TerminalMessage
}

func newMemoryTerminalConn(t *testing.T) *memoryTerminalConn {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return &memoryTerminalConn{ctx: ctx, cancel: cancel, ready: make(chan struct{}), input: make(chan memoryTerminalMessage, 8), output: make(chan v1.TerminalMessage, 64)}
}

func (c *memoryTerminalConn) Ready() error { c.once.Do(func() { close(c.ready) }); return nil }

func (c *memoryTerminalConn) ReadMessage() (int, []byte, error) {
	select {
	case <-c.ctx.Done():
		return 0, nil, c.ctx.Err()
	case msg := <-c.input:
		return msg.kind, msg.data, nil
	}
}

func (c *memoryTerminalConn) WriteMessage(kind int, data []byte) error {
	if kind != websocket.TextMessage {
		return errors.New("unexpected binary terminal response")
	}
	var msg v1.TerminalMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		return err
	}
	select {
	case c.output <- msg:
		return nil
	case <-c.ctx.Done():
		return c.ctx.Err()
	}
}

func (c *memoryTerminalConn) Close() error { c.cancel(); return nil }

func (c *memoryTerminalConn) send(t *testing.T, msg v1.TerminalMessage) {
	t.Helper()
	data, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	c.input <- memoryTerminalMessage{kind: websocket.TextMessage, data: data}
}

func TestDefaultTerminalCommand(t *testing.T) {
	t.Setenv("SHELL", "/preferred/shell")
	for _, backend := range []string{"container", "docker", "wslc"} {
		command := defaultTerminalCommand(backend)
		if command.Dir != "." || len(command.Args) != 1 || command.Args[0] != "/bin/sh" {
			t.Fatalf("%s default: %+v", backend, command)
		}
		if shell := DefaultShellForBackend(backend); shell != "/bin/sh" {
			t.Fatalf("%s reported shell: %q", backend, shell)
		}
	}
	if runtime.GOOS == "windows" {
		preferred, err := exec.LookPath("powershell.exe")
		if err != nil {
			preferred = "cmd.exe"
		}
		if command := defaultTerminalCommand("local"); command.Args[0] != preferred || command.Dir != "." {
			t.Fatalf("PowerShell default: %+v", command)
		}
		if shell := DefaultShellForBackend("local"); shell != filepath.Base(preferred) {
			t.Fatalf("reported Windows shell: %q", shell)
		}
		t.Setenv("PATH", t.TempDir())
		if command := defaultTerminalCommand("local"); command.Args[0] != "cmd.exe" {
			t.Fatalf("cmd fallback: %+v", command)
		}
		if shell := DefaultShellForBackend("local"); shell != "cmd.exe" {
			t.Fatalf("reported cmd fallback: %q", shell)
		}
		return
	}
	if command := defaultTerminalCommand("local"); command.Args[0] != "/preferred/shell" {
		t.Fatalf("SHELL default: %+v", command)
	}
	if shell := DefaultShellForBackend("local"); shell != "/preferred/shell" {
		t.Fatalf("reported SHELL default: %q", shell)
	}
	t.Setenv("SHELL", "")
	if command := defaultTerminalCommand("local"); command.Args[0] != "/bin/sh" {
		t.Fatalf("sh fallback: %+v", command)
	}
	if shell := DefaultShellForBackend("local"); shell != "/bin/sh" {
		t.Fatalf("reported sh fallback: %q", shell)
	}
}

func TestDirectTerminalRejectsBrowserOrigin(t *testing.T) {
	s := newLocalTestServer(t)
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	conn, response, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/v1/machines/local/terminal", http.Header{
		"Authorization": {"Bearer " + strings.Repeat("t", 32)}, "Origin": {"https://browser.example"},
	})
	if conn != nil {
		closeServerTestResource(t, conn)
	}
	if response != nil {
		defer closeServerTestResource(t, response.Body)
	}
	if err == nil || response == nil || response.StatusCode != http.StatusForbidden {
		t.Fatalf("browser-origin terminal upgrade: response=%+v, error=%v", response, err)
	}
}

func TestDirectTerminalDefaultShell(t *testing.T) {
	s := newLocalTestServer(t)
	if runtime.GOOS != "windows" {
		t.Setenv("SHELL", "/bin/sh")
	}
	for _, command := range []*v1.Command{nil, {}} {
		conn, _ := testTerminalConnection(t, func(conn *websocket.Conn) { s.serveTerminal(s.ctx, s.localInfo(), conn) })
		sendTerminalTestFrame(t, conn, v1.TerminalMessage{Type: "start", Command: command, Rows: 24, Cols: 160})
		line := "exit 3\n"
		if runtime.GOOS == "windows" {
			line = "exit 3\r"
		}
		sendTerminalTestFrame(t, conn, v1.TerminalMessage{Type: "input", Data: []byte(line)})
		for {
			if err := conn.SetReadDeadline(time.Now().Add(15 * time.Second)); err != nil {
				t.Fatal(err)
			}
			var msg v1.TerminalMessage
			if err := conn.ReadJSON(&msg); err != nil {
				t.Fatal(err)
			}
			if msg.Type == "error" {
				t.Fatalf("default shell failed: %+v", msg.Error)
			}
			if msg.Type == "exit" {
				if msg.Result == nil || msg.Result.ExitCode != 3 {
					t.Fatalf("default shell exit: %+v", msg.Result)
				}
				break
			}
		}
	}
}

type terminalCapabilityBackend struct {
	machine.ContainerBackend
}

func (*terminalCapabilityBackend) Inspect(_ context.Context, id string) (machine.ContainerInfo, error) {
	return machine.ContainerInfo{Info: machine.Info{ID: id, Backend: "docker"}}, nil
}

func (*terminalCapabilityBackend) Close() error { return nil }

func TestTunnelTerminalRejectsBeforeReady(t *testing.T) {
	s := newLocalTestServer(t)
	s.docker = &terminalCapabilityBackend{}
	for _, path := range []string{
		"/v1/machines", "/v1/machines/local/terminal/extra", "/v1/machines/local/terminal?x=1",
		"/v1/machines/loc%61l/terminal", "/v1/machines/../terminal", "/v1/ports/80/socket",
		"https://evil.example/v1/machines/local/terminal", "/v1/machines/" + strings.Repeat("a", 64) + "/terminal",
	} {
		t.Run(path, func(t *testing.T) {
			conn := newMemoryTerminalConn(t)
			err := s.HandleTunnelWS(context.Background(), path, nil, conn)
			var public *tunnel.WSCloseError
			if !errors.As(err, &public) || public.Status != websocket.ClosePolicyViolation {
				t.Fatalf("path rejection: %v", err)
			}
			select {
			case <-conn.ready:
				t.Fatal("sent ready before checking route and capability")
			default:
			}
		})
	}
}

func TestTunnelTerminalShutdownBeforeStart(t *testing.T) {
	s := newLocalTestServer(t)
	conn := newMemoryTerminalConn(t)
	done := make(chan error, 1)
	go func() {
		done <- s.HandleTunnelWS(conn.ctx, "/v1/machines/local/terminal", http.Header{"Origin": {"https://backend.example"}}, conn)
	}()
	select {
	case <-conn.ready:
	case <-time.After(2 * time.Second):
		t.Fatal("terminal was not ready without HTTP hijacking")
	}
	closed := make(chan error, 1)
	go func() { closed <- s.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server shutdown waited for duplex start")
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("duplex handler survived server shutdown")
	}
}

func TestTunnelTerminalProtocolAndPrivateErrors(t *testing.T) {
	s := newLocalTestServer(t)
	for _, tc := range []struct {
		name string
		kind int
		data string
	}{
		{name: "binary", kind: websocket.BinaryMessage, data: `{}`},
		{name: "invalid JSON", kind: websocket.TextMessage, data: `{`},
		{name: "start failure", kind: websocket.TextMessage, data: `{"type":"start","rows":24,"cols":80,"command":{"Args":["gam-private-path-must-not-leak"]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := newMemoryTerminalConn(t)
			conn.input <- memoryTerminalMessage{kind: tc.kind, data: []byte(tc.data)}
			err := s.HandleTunnelWS(conn.ctx, "/v1/machines/local/terminal", nil, conn)
			if err == nil || strings.Contains(err.Error(), "gam-private-path") {
				t.Fatalf("private error escaped: %v", err)
			}
			if tc.name == "start failure" {
				msg := <-conn.output
				if msg.Error == nil || msg.Error.Code != "terminal_start_failed" || strings.Contains(msg.Error.Message, "gam-private-path") {
					t.Fatalf("private terminal error escaped: %+v", msg)
				}
			}
		})
	}
}

func TestServeTerminalDuplexInProcess(t *testing.T) {
	s := newLocalTestServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn := newMemoryTerminalConn(t)
	args := []string{"/bin/sh", "-c", "printf in-process"}
	if runtime.GOOS == "windows" {
		args = []string{"cmd.exe", "/d", "/c", "echo in-process"}
	}
	conn.send(t, v1.TerminalMessage{Type: "start", Command: &v1.Command{Args: args}, Rows: 24, Cols: 80})
	readMsg := func(msg *v1.TerminalMessage) error {
		_, data, err := conn.ReadMessage()
		if err != nil {
			return err
		}
		return json.Unmarshal(data, msg)
	}
	writeMsg := func(msg v1.TerminalMessage) error { conn.output <- msg; return nil }
	if err := s.ServeTerminalDuplex(ctx, "local", readMsg, writeMsg); err != nil {
		t.Fatal(err)
	}
	closeServerTestResource(t, conn)
	var output strings.Builder
	for {
		select {
		case msg := <-conn.output:
			output.Write(msg.Data)
			if msg.Type == "exit" {
				if !strings.Contains(output.String(), "in-process") || msg.Result == nil || msg.Result.ExitCode != 0 {
					t.Fatalf("in-process terminal: output=%q, result=%+v", output.String(), msg.Result)
				}
				return
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
}
